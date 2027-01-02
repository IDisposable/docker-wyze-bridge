// Package wyzectl talks to go2rtc's Wyze device-control HTTP endpoints
// (part of our private go2rtc fork's `pkg/wyze/control.go` surface).
//
// The set endpoints are send-only: every call returns error only on
// transport or 4xx/5xx response; the camera's actual state change is
// not synchronously confirmed. GetParams and GetVideoParam read the
// current settings back.
//
// All calls require the camera to have an active streaming session (a
// Wyze TUTK producer inside go2rtc). Absent that, endpoints 404; the
// caller should treat 404 as "camera offline" and either wait for
// reconnect or surface the failure to MQTT. A client from Woken sends
// wake=1, so go2rtc dials the camera for the command when no viewer
// holds a session.
//
// Scoping: TUTK cameras only. Doorbell / OG / floodlight-pro cameras
// route through mars-webcsrv WebRTC and don't share this control
// plane. For those, use the Wyze cloud API instead (`internal/wyzeapi`).
//
// Wire ground truth: opcodes and payload layouts come from
// wyzecam/tutk_protocol.py @ mrlt8/docker-wyze-bridge blob 73dded9c
// (65-class catalog, verified against real hardware for years). See
// DOCS/fork-control-plane-patch.md for the full mapping.
package wyzectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// Client sends Wyze device-control commands to go2rtc.
//
// Method surface mirrors the fork's `pkg/wyze/control.go` — one Go
// method per HTTP endpoint per Wyze-semantic command. Endpoint names
// are camera-user-visible ("spotlight", "ir_led") not K-code-visible,
// so the wire opcode can change on the fork side without breaking us.
// The client is safe for concurrent use.
type Client struct {
	baseURL    string
	httpClient *http.Client
	log        zerolog.Logger
	wake       string // wake query value, "" for none
	stream     func(cam string) string

	// Basic-auth credentials matching what go2rtc's api.username /
	// api.password expect (see GO2RTC_API_USERNAME / GO2RTC_API_PASSWORD
	// from #123). Both empty = no auth header sent.
	authUsername string
	authPassword string

	ir, night, light, card *support

	invert *Inverter // nil for no rules
}

// NewClient constructs a wyzectl Client. baseURL is the go2rtc HTTP
// root — same value passed to go2rtcmgr.NewAPIClient (typically
// "http://127.0.0.1:<GO2RTC_API_PORT>"). The client uses a short
// timeout because these are fire-and-forget IOCtrl frames that should
// complete in a single roundtrip.
func NewClient(baseURL string, log zerolog.Logger) *Client {
	return &Client{
		baseURL:    baseURL,
		httpClient: &http.Client{Timeout: 5 * time.Second},
		log:        log,
		ir:         &support{cams: map[string]supportState{}},
		night:      &support{cams: map[string]supportState{}},
		light:      &support{cams: map[string]supportState{}},
		card:       &support{cams: map[string]supportState{}},
	}
}

// wakeTimeout caps a call that may dial the camera first. A dozing
// camera can take 40s to answer.
const wakeTimeout = 45 * time.Second

// Woken returns a copy of c that sends wake=1, so go2rtc dials the
// camera when no viewer holds a session, and keeps it for a short time
// after the command. Calls wait up to wakeTimeout. Call after
// SetBasicAuth.
func (c *Client) Woken() *Client {
	w := *c
	w.wake = "1"
	w.httpClient = &http.Client{Timeout: wakeTimeout}
	return &w
}

// ControlWoken is Woken with wake=control: go2rtc opens a commands-only
// session, with no video, from the stream's wyze:// source.
func (c *Client) ControlWoken() *Client {
	w := c.Woken()
	w.wake = "control"
	return w
}

// SetBasicAuth attaches credentials to every request. Empty username
// or password disables auth (both fields must be set for auth to fire).
// Idempotent; call from main.go with the same GO2RTC_API_USERNAME /
// GO2RTC_API_PASSWORD used by go2rtcmgr.APIClient.
func (c *Client) SetBasicAuth(username, password string) {
	c.authUsername = username
	c.authPassword = password
}

// SetStreams gives the name of the go2rtc stream that takes a camera's
// commands, for a camera whose video does not come over TUTK. No viewer
// keeps a session open there, so each command opens a commands-only one; a
// read does it only on a Woken client. Call before Woken.
func (c *Client) SetStreams(stream func(cam string) string) { c.stream = stream }

// commandStream is the stream for cam's commands, and whether it is
// another one than the video's.
func (c *Client) commandStream(cam string) (name string, own bool) {
	if c.stream != nil {
		if s := c.stream(cam); s != cam {
			return s, true
		}
	}
	return cam, false
}

// ErrCameraOffline is returned when the requested camera has no session
// that takes the command, because it does not stream. Distinguishable
// from other 4xx errors so the MQTT subscriber can log a warning and not
// a bug.
var ErrCameraOffline = errors.New("the camera does not stream; start its stream first")

// ErrNoPosition is returned for a command that needs the position in degrees
// of a camera that does not report it, such as a Lake or Gwell camera.
var ErrNoPosition = errors.New("this camera does not report its position")

// ErrControlNotSupported is returned when the go2rtc build doesn't
// expose the requested endpoint — either the fork isn't in use, or the
// endpoint was removed. Different from ErrCameraOffline because the
// operator can fix this one (rebuild against the fork).
var ErrControlNotSupported = errors.New("wyzectl: go2rtc build lacks this control endpoint")

// ErrModelNotSupported is returned when go2rtc refuses the command for
// the camera model (HTTP 501), such as bitrate on WYZEDB3.
var ErrModelNotSupported = errors.New("wyzectl: command not supported on this camera model")

// NightVisionMode is the tri-state accepted by SetNightVision.
// Byte values match K10042SetNightVisionStatus (wyzecam
// tutk_protocol.py:413).
type NightVisionMode byte

const (
	NightVisionOn   NightVisionMode = 1
	NightVisionOff  NightVisionMode = 2
	NightVisionAuto NightVisionMode = 3
)

// String returns the MQTT-friendly form ("off"/"on"/"auto"/"unknown").
func (m NightVisionMode) String() string {
	switch m {
	case NightVisionOff:
		return "off"
	case NightVisionOn:
		return "on"
	case NightVisionAuto:
		return "auto"
	default:
		return "unknown"
	}
}

// ParseNightVisionMode accepts the MQTT input shapes for night-vision:
// "off"/"on"/"auto" case-insensitive, or the raw byte-string ("1"/"2"/"3").
// Returns ok=false on unrecognised input so the caller can reject
// without publishing spurious state.
func ParseNightVisionMode(raw string) (NightVisionMode, bool) {
	switch raw {
	case "1", "on", "ON", "On":
		return NightVisionOn, true
	case "2", "off", "OFF", "Off":
		return NightVisionOff, true
	case "3", "auto", "AUTO", "Auto":
		return NightVisionAuto, true
	}
	return 0, false
}

// IRLEDMode is the K10046 value (wyzecam tutk_protocol.py:444). On a camera
// with far and near IR LEDs it switches the far ones only (tested on a V3).
type IRLEDMode byte

const (
	IRLEDOn  IRLEDMode = 1
	IRLEDOff IRLEDMode = 2
)

// SetSpotlight toggles the visible-light spotlight on hardware that has
// one (V3 Spotlight edition, Floodlight lineage). Silent no-op on
// non-spotlight hardware — the camera drops the K10646 frame.
// K10646SetSpotlightStatus, payload `[on:1]` where 1=on, 2=off.
func (c *Client) SetSpotlight(ctx context.Context, cam string, on bool) error {
	return c.postJSON(ctx, cam, "spotlight", map[string]bool{"on": on})
}

// SetIRLED toggles the IR illuminator. On a camera with far and near IR
// LEDs, on is far and off turns off both. Any other camera takes
// K10046SetIRLEDStatus, payload `[mode:1]`, a silent no-op without IR LEDs.
func (c *Client) SetIRLED(ctx context.Context, cam string, on bool) error {
	mode, r := IRLEDOff, IRRangeOff
	if on {
		mode, r = IRLEDOn, IRRangeFar
	}
	if !c.ir.skip(cam) {
		if err := c.SetIRRange(ctx, cam, r); err == nil || errors.Is(err, ErrCameraOffline) {
			return err
		}
	}
	return c.postJSON(ctx, cam, "ir_led", map[string]byte{"mode": byte(mode)})
}

// IRRange says which IR LEDs a camera with far and near LEDs uses.
type IRRange string

const (
	IRRangeOff  IRRange = "off"
	IRRangeNear IRRange = "near"
	IRRangeFar  IRRange = "far"
)

// ParseIRRange accepts "off", "near" and "far".
func ParseIRRange(raw string) (IRRange, bool) {
	switch r := IRRange(raw); r {
	case IRRangeOff, IRRangeNear, IRRangeFar:
		return r, true
	}
	return "", false
}

// ErrNoIRRange is returned for a camera that does not report far and near
// IR LEDs.
var ErrNoIRRange = errors.New("wyzectl: camera has no far and near IR LEDs")

// After optionalTries commands with no answer, the client does not ask a camera
// for optionalRetry. Each unanswered command takes some seconds.
const (
	optionalTries = 3
	optionalRetry = time.Hour
)

// support remembers which cameras answer an optional command. The copies
// from Woken share it.
type support struct {
	mu   sync.Mutex
	cams map[string]supportState
}

type supportState struct {
	answers bool
	fails   int
	last    time.Time
}

func (s *support) skip(cam string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.cams[cam]
	return !st.answers && st.fails >= optionalTries && time.Since(st.last) < optionalRetry
}

// note records the result of an optional command. An error that says
// nothing about the camera is not counted.
func (s *support) note(cam string, err error) {
	var transport *url.Error
	fails := 0
	switch {
	case err == nil:
	case errors.Is(err, ErrControlNotSupported), errors.Is(err, ErrModelNotSupported):
		fails = optionalTries
	case errors.Is(err, ErrCameraOffline), errors.As(err, &transport):
		return
	default:
		fails = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.cams[cam]
	s.cams[cam] = supportState{
		answers: st.answers || err == nil,
		fails:   st.fails + fails,
		last:    time.Now(),
	}
}

// NightTrigger says when automatic night vision switches on.
type NightTrigger string

const (
	NightTriggerDusk NightTrigger = "dusk"
	NightTriggerDark NightTrigger = "dark"
)

// ParseNightTrigger accepts "dusk" and "dark".
func ParseNightTrigger(raw string) (NightTrigger, bool) {
	switch v := NightTrigger(raw); v {
	case NightTriggerDusk, NightTriggerDark:
		return v, true
	}
	return "", false
}

// ErrNoNightTrigger is returned for a camera that does not report the
// setting.
var ErrNoNightTrigger = errors.New("wyzectl: camera has no night vision trigger")

type nightTrigger struct {
	Trigger NightTrigger `json:"trigger"`
}

// SetNightTrigger selects when automatic night vision switches on.
// K10626, `[1]` dusk, `[2]` dark. go2rtc waits for the camera's reply.
func (c *Client) SetNightTrigger(ctx context.Context, cam string, v NightTrigger) error {
	err := c.postJSON(ctx, cam, "night_trigger", nightTrigger{v})
	c.night.note(cam, err)
	return err
}

// GetNightTrigger reads when automatic night vision switches on (K10624).
func (c *Client) GetNightTrigger(ctx context.Context, cam string) (NightTrigger, error) {
	if c.night.skip(cam) {
		return "", ErrNoNightTrigger
	}
	var t nightTrigger
	err := c.getJSON(ctx, cam, "night_trigger", &t)
	c.night.note(cam, err)
	if err != nil {
		return "", err
	}
	return t.Trigger, nil
}

type irGroups struct {
	Far  bool `json:"far"`
	Near bool `json:"near"`
}

// SetIRRange turns on the far or the near IR LEDs, or turns off both.
// K10622, `[2, 1, far, 2, near]`, 1 on, 2 off. go2rtc waits for the
// camera's reply.
func (c *Client) SetIRRange(ctx context.Context, cam string, r IRRange) error {
	err := c.postJSON(ctx, cam, "ir_groups", irGroups{Far: r == IRRangeFar, Near: r == IRRangeNear})
	c.ir.note(cam, err)
	return err
}

// GetIRRange reads the far and near IR LEDs (K10620). Both on is far: the
// near LEDs then make no visible difference.
func (c *Client) GetIRRange(ctx context.Context, cam string) (IRRange, error) {
	if c.ir.skip(cam) {
		return "", ErrNoIRRange
	}
	var g irGroups
	err := c.getJSON(ctx, cam, "ir_groups", &g)
	c.ir.note(cam, err)
	switch {
	case err != nil:
		return "", err
	case g.Far:
		return IRRangeFar, nil
	case g.Near:
		return IRRangeNear, nil
	}
	return IRRangeOff, nil
}

// SetNightVision picks on/off/auto.
// K10042SetNightVisionStatus, payload `[status:1]` where
// 1=on, 2=off, 3=auto.
func (c *Client) SetNightVision(ctx context.Context, cam string, mode NightVisionMode) error {
	return c.postJSON(ctx, cam, "night_vision", map[string]byte{"mode": byte(mode)})
}

// SetSiren toggles the built-in alarm siren.
// K10630SetAlarmFlashing, payload `[v, v]` (value duplicated).
// 1=on, 2=off. On models with both a siren and a flashing status LED,
// this fires both simultaneously — there is no separate opcode for
// flash-only vs siren-only.
//
// Hardware siren on V3-family cameras is LOUD (~90-100dB). Wire this
// to reflexive automation only with a safety guard — the bridge's
// SIREN_ENABLED env var defaults to false to require explicit opt-in.
func (c *Client) SetSiren(ctx context.Context, cam string, on bool) error {
	return c.postJSON(ctx, cam, "siren", map[string]bool{"on": on})
}

// SetHorizontalFlip flips the image horizontally.
// K10052 variant, 6-byte payload with horizontal at index [4].
// 1=on, 2=off.
func (c *Client) SetHorizontalFlip(ctx context.Context, cam string, on bool) error {
	defer c.invert.expire(cam)
	return c.postJSON(ctx, cam, "hor_flip", map[string]bool{"on": on})
}

// SetVerticalFlip flips the image vertically.
// K10052 variant, 6-byte payload with vertical at index [5].
// 1=on, 2=off. Combine both for 180° rotation.
func (c *Client) SetVerticalFlip(ctx context.Context, cam string, on bool) error {
	defer c.invert.expire(cam)
	return c.postJSON(ctx, cam, "ver_flip", map[string]bool{"on": on})
}

// TakePhoto asks the camera to capture a photo to its local SD card.
// K10058TakePhoto, payload `[1]` (always). Silent no-op on cameras
// without an SD card. Doesn't return the photo — retrieval is a
// separate BOA-server flow.
func (c *Client) TakePhoto(ctx context.Context, cam string) error {
	return c.postJSON(ctx, cam, "take_photo", nil)
}

// RotationDirection is the discrete direction accepted by
// RotateByAction. The fork maps it onto K11002SetRotaryByAction's
// separate horizontal/vertical bytes (wyzecam tutk_protocol.py:995).
type RotationDirection byte

const (
	RotationStop  RotationDirection = 0
	RotationLeft  RotationDirection = 1
	RotationRight RotationDirection = 2
	RotationUp    RotationDirection = 3
	RotationDown  RotationDirection = 4
)

// ParseRotationDirection accepts "left"/"right"/"up"/"down"/"stop"
// (case-insensitive). ok=false on anything else.
func ParseRotationDirection(raw string) (RotationDirection, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "stop":
		return RotationStop, true
	case "left":
		return RotationLeft, true
	case "right":
		return RotationRight, true
	case "up":
		return RotationUp, true
	case "down":
		return RotationDown, true
	}
	return 0, false
}

// RotateByAction starts the pan/tilt motor moving in a direction of the
// picture at speed 1-9 (0 = firmware default 5). The motor keeps going until it
// hits its travel limit or receives RotationStop, so press-and-hold
// UIs send the direction on press and RotationStop on release.
//
// Verified on HL_PAN3 firmware 4.50.17.25 via K11006 position readback.
func (c *Client) RotateByAction(ctx context.Context, cam string, dir RotationDirection, speed uint8) error {
	if dir > RotationDown {
		return fmt.Errorf("wyzectl: rotate_action direction %d outside [0, 4]", dir)
	}
	post := c.postStop
	if dir != RotationStop {
		dir = c.PTZSwap(ctx, cam).Direction(dir)
		post = c.postMotor
	}
	// Dir is the field the fork's handler reads (no json tag).
	// direction is the name this client has always sent. Both go out
	// so either decoder accepts the body.
	return post(ctx, cam, "rotate_action", struct {
		Direction byte `json:"direction"`
		Dir       byte `json:"Dir"`
		Speed     byte `json:"speed"`
	}{Direction: byte(dir), Dir: byte(dir), Speed: speed})
}

// RotateByDegree moves the pan/tilt motor by relative degrees.
// K11000SetRotaryByDegree, payload `<hhB` = int16 h, int16 v, uint8 speed.
//
// Firmware quirk (#862): `v` values outside int8 range (-128..127) are
// rejected by the camera even though the wire format allocates int16.
// We enforce the tighter range client-side to fail fast.
//
// Note: HL_PAN3 firmware 4.50 accepts the command but barely moves
// (a few degrees regardless of h/v); prefer SetPTZPosition for
// precise moves on that model.
func (c *Client) RotateByDegree(ctx context.Context, cam string, hDeg, vDeg int16, speed uint8) error {
	if vDeg < -128 || vDeg > 127 {
		return fmt.Errorf("wyzectl: rotate_degree vDeg %d outside [-128, 127] (firmware limit, #862)", vDeg)
	}
	return c.postMotor(ctx, cam, "rotate_degree", map[string]any{
		"h":     hDeg,
		"v":     vDeg,
		"speed": speed,
	})
}

// PTZPosition is the motor's absolute position as reported by
// K11006/K11007. On HL_PAN3, Horizontal is 0-359 (increasing = camera
// turns left) and Vertical is 0-180 (0 = straight up, increasing =
// tilting down). Older Pan models use a 0-40 vertical range.
type PTZPosition struct {
	Vertical   uint8  `json:"vertical"`
	Horizontal uint16 `json:"horizontal"`
}

// SetPTZPosition moves the pan/tilt motor to an absolute position.
// K11018SetPTZPosition, payload `<IBH` = uint32 timestamp-ms, uint8
// vertical, uint16 horizontal. The fork's HTTP handler injects the
// timestamp; callers supply vertical and horizontal.
//
// Bounds are the widest seen across Pan models (vertical 0-180 on
// HL_PAN3, 0-40 on earlier Pans; horizontal 0-359). The firmware
// clamps anything beyond its own mechanical range.
//
// Verified on HL_PAN3 firmware 4.50.17.25.
func (c *Client) SetPTZPosition(ctx context.Context, cam string, vertical uint8, horizontal uint16) error {
	if vertical > 180 {
		return fmt.Errorf("wyzectl: ptz_position vertical %d outside [0, 180]", vertical)
	}
	if horizontal > 359 {
		return fmt.Errorf("wyzectl: ptz_position horizontal %d outside [0, 359]", horizontal)
	}
	// v/h are this client's names. Vertical/Horizontal are the fields
	// the fork handler reads today.
	return c.postMotor(ctx, cam, "ptz_position", struct {
		V          uint8  `json:"v"`
		H          uint16 `json:"h"`
		Vertical   uint8  `json:"Vertical"`
		Horizontal uint16 `json:"Horizontal"`
	}{V: vertical, H: horizontal, Vertical: vertical, Horizontal: horizontal})
}

// GetPTZPosition reads the motor's current absolute position
// (GET /api/wyze/ptz_state, backed by K11006GetCurCruisePoint).
func (c *Client) GetPTZPosition(ctx context.Context, cam string) (PTZPosition, error) {
	var pos PTZPosition
	if cam == "" {
		return pos, errors.New("wyzectl: camera name required")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", c.url("ptz_state", cam), nil)
	if err != nil {
		return pos, fmt.Errorf("wyzectl: build ptz_state: %w", err)
	}
	if c.authUsername != "" && c.authPassword != "" {
		req.SetBasicAuth(c.authUsername, c.authPassword)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return pos, fmt.Errorf("wyzectl: ptz_state %s: %w", cam, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if err := mapStatus(resp.StatusCode, body, "ptz_state", cam); err != nil {
		return pos, err
	}
	if err := json.Unmarshal(body, &pos); err != nil {
		return pos, fmt.Errorf("wyzectl: ptz_state %s: decode: %w", cam, err)
	}
	return pos, nil
}

// Step turns the camera by deg degrees in a direction of its picture. It reads
// the position and moves to an absolute one, so a slow network cannot make the
// turn longer.
func (c *Client) Step(ctx context.Context, cam string, dir RotationDirection, deg int) error {
	pos, err := c.GetPTZPosition(ctx, cam)
	if err != nil {
		return err
	}
	v, h := stepPosition(pos, c.PTZSwap(ctx, cam).Direction(dir), deg)
	return c.SetPTZPosition(ctx, cam, v, h)
}

// stepPosition computes the absolute target for a relative step in a motor
// direction (Swap).
// Observed on HL_PAN3: horizontal grows as the camera turns left
// (0-359, hard stops at both ends, no wraparound) and vertical grows
// as it tilts down (0 = straight up, 180 = straight down). Targets
// are clamped; the firmware clamps further to its mechanical range.
func stepPosition(pos PTZPosition, dir RotationDirection, deg int) (uint8, uint16) {
	v, h := int(pos.Vertical), int(pos.Horizontal)
	switch dir {
	case RotationLeft:
		h += deg
	case RotationRight:
		h -= deg
	case RotationUp:
		v -= deg
	case RotationDown:
		v += deg
	}
	return uint8(min(max(v, 0), 180)), uint16(min(max(h, 0), 359))
}

// ResetRotation returns the motor to its calibrated home position.
// K11004ResetRotatePosition, payload `[position:1]` (3 in the wyzecam
// reference implementation). On HL_PAN3 this runs a full calibration
// sweep before settling, which takes ~20s.
func (c *Client) ResetRotation(ctx context.Context, cam string) error {
	return c.postMotor(ctx, cam, "reset_rotation", nil)
}

// SetPanCruise turns the pan camera cruise loop on or off (K11016).
func (c *Client) SetPanCruise(ctx context.Context, cam string, on bool) error {
	return c.postMotor(ctx, cam, "pan_cruise", map[string]bool{"on": on})
}

// CruisePoint is one stop of a pan camera's cruise loop. Time is the
// wait at the point in seconds; 0 sends the camera's default, 10.
type CruisePoint struct {
	Vertical   uint8  `json:"vertical"`
	Horizontal uint16 `json:"horizontal"`
	Time       uint8  `json:"time"`
}

// GetCruisePoints reads the stored cruise points (K11010).
func (c *Client) GetCruisePoints(ctx context.Context, cam string) ([]CruisePoint, error) {
	var body struct {
		Points []CruisePoint `json:"points"`
	}
	if err := c.getJSON(ctx, cam, "cruise_points", &body); err != nil {
		return nil, err
	}
	return body.Points, nil
}

// SetCruisePoints stores the cruise points (K11012).
func (c *Client) SetCruisePoints(ctx context.Context, cam string, points []CruisePoint) error {
	if points == nil {
		points = []CruisePoint{}
	}
	return c.postJSON(ctx, cam, "cruise_points", map[string]any{"points": points})
}

// SetMotionTracking turns pan-cam motion tracking on or off (K11022).
func (c *Client) SetMotionTracking(ctx context.Context, cam string, on bool) error {
	return c.postJSON(ctx, cam, "motion_tracking", map[string]bool{"on": on})
}

// SetStatusLight turns the status LED on or off. K10032, `[v]`, 1 on,
// 2 off.
func (c *Client) SetStatusLight(ctx context.Context, cam string, on bool) error {
	return c.postJSON(ctx, cam, "status_light", map[string]bool{"on": on})
}

// SetMotionDetection turns the camera's motion alarm on or off. go2rtc
// picks K10202 or K10206 by model, `[v, 0]`, 1 on, 2 off.
func (c *Client) SetMotionDetection(ctx context.Context, cam string, on bool) error {
	return c.postJSON(ctx, cam, "motion_detection", map[string]bool{"on": on})
}

// SetMotionTagging turns the motion box overlay on or off. K10292,
// `[v]`, 1 on, 2 off.
func (c *Client) SetMotionTagging(ctx context.Context, cam string, on bool) error {
	return c.postJSON(ctx, cam, "motion_tagging", map[string]bool{"on": on})
}

// SetSwitch turns a picture or sound setting on or off: record_sound
// (K10332), time_watermark (K10072), logo_watermark (K10076) or
// sound_detection (K10256).
func (c *Client) SetSwitch(ctx context.Context, cam, name string, on bool) error {
	return c.postJSON(ctx, cam, name, map[string]bool{"on": on})
}

// SetPercent sets motion_sensitivity (K10206) or sound_sensitivity
// (K10256), 1 to 100.
func (c *Client) SetPercent(ctx context.Context, cam, name string, v int) error {
	return c.postJSON(ctx, cam, name, map[string]int{"value": v})
}

// LightInfo is the state of a camera's own light. nil is not reported, or
// not to be changed.
type LightInfo struct {
	On             *bool `json:"on,omitempty"`
	Brightness     *int  `json:"brightness,omitempty"` // 1 to 100
	FlashWithSiren *bool `json:"flash_with_siren,omitempty"`
}

// ErrNoLight is returned for a camera that does not report its light.
var ErrNoLight = errors.New("wyzectl: camera does not report a light")

// SetLight writes the values of info to the light of an HL_CFL2 or an
// HL_BC (K10790).
func (c *Client) SetLight(ctx context.Context, cam string, info LightInfo) error {
	return c.postJSON(ctx, cam, "light", info)
}

// GetLight reads the light of an HL_CFL2, an HL_BC (K10788) or an HL_CAM4
// (K10820).
func (c *Client) GetLight(ctx context.Context, cam string) (LightInfo, error) {
	var info LightInfo
	if c.light.skip(cam) {
		return info, ErrNoLight
	}
	err := c.getJSON(ctx, cam, "light", &info)
	c.light.note(cam, err)
	return info, err
}

// Card is the microSD card as the camera reported it at the login of its
// session. The sizes are in MiB.
type Card struct {
	Status   int `json:"status"`
	Capacity int `json:"capacity"`
	Free     int `json:"free"`
}

// State is "ready" or "none"; "" is a status that is not known.
func (c Card) State() string {
	switch c.Status {
	case 1:
		return "ready"
	case 2:
		return "none"
	}
	return ""
}

// UsedPercent is the used part of the card; nil is not known.
func (c Card) UsedPercent() *int {
	if c.State() != "ready" || c.Capacity <= 0 || c.Free < 0 || c.Free > c.Capacity {
		return nil
	}
	percent := (c.Capacity - c.Free) * 100 / c.Capacity
	return &percent
}

// ErrNoCard is returned for a camera that does not report its microSD card.
var ErrNoCard = errors.New("wyzectl: camera does not report a microSD card")

// GetCard returns what the camera said about its microSD card at the login.
// go2rtc asks the camera nothing for it.
func (c *Client) GetCard(ctx context.Context, cam string) (Card, error) {
	var card Card
	if c.card.skip(cam) {
		return card, ErrNoCard
	}
	err := c.getJSON(ctx, cam, "card", &card)
	c.card.note(cam, err)
	return card, err
}

// SetBitrate sets the video bitrate in kbps, 1 to 65535. K10052.
func (c *Client) SetBitrate(ctx context.Context, cam string, kbps int) error {
	if kbps < 1 || kbps > 0xFFFF {
		return fmt.Errorf("wyzectl: bitrate %d outside [1, 65535]", kbps)
	}
	return c.postJSON(ctx, cam, "bitrate", map[string]int{"value": kbps})
}

// SetFPS sets the frame rate, 1 to 255. K10052.
func (c *Client) SetFPS(ctx context.Context, cam string, fps int) error {
	if fps < 1 || fps > 0xFF {
		return fmt.Errorf("wyzectl: fps %d outside [1, 255]", fps)
	}
	return c.postJSON(ctx, cam, "fps", map[string]int{"value": fps})
}

// GetParams reads the camera's settings with K10020. The keys are the
// param_info ids as strings ("1" status light, "2" night vision, "3"
// bitrate, "4" resolution, "5" fps, "6" and "7" flip, "13" motion
// detection, "21" motion tagging, "50" IR LED, "8" time watermark, "15"
// sound detection, "23" and "24" motion and sound sensitivity in 1/255,
// "26" record sound, "47" logo watermark). Some firmware leaves out
// bitrate and resolution; GetVideoParam has them.
func (c *Client) GetParams(ctx context.Context, cam string) (map[string]any, error) {
	var params map[string]any
	if err := c.getJSON(ctx, cam, "params", &params); err != nil {
		return nil, err
	}
	return params, nil
}

// VideoParam is the K10050 reply.
type VideoParam struct {
	Bitrate int `json:"bitrate"`
	Res     int `json:"res"`
	FPS     int `json:"fps"`
	HorFlip int `json:"hor_flip"`
	VerFlip int `json:"ver_flip"`
}

// GetVideoParam reads bitrate, resolution, fps and flip with K10050.
func (c *Client) GetVideoParam(ctx context.Context, cam string) (VideoParam, error) {
	var vp VideoParam
	err := c.getJSON(ctx, cam, "video_param", &vp)
	return vp, err
}

// getJSON GETs {baseURL}/api/wyze/{command}?src={cam} and decodes the
// reply into out.
func (c *Client) getJSON(ctx context.Context, cam, command string, out any) error {
	if cam == "" {
		return errors.New("wyzectl: camera name required")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", c.url(command, cam), nil)
	if err != nil {
		return fmt.Errorf("wyzectl: build %s: %w", command, err)
	}
	if c.authUsername != "" && c.authPassword != "" {
		req.SetBasicAuth(c.authUsername, c.authPassword)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("wyzectl: %s %s: %w", command, cam, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if err := mapStatus(resp.StatusCode, body, command, cam); err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("wyzectl: %s %s: decode: %w", command, cam, err)
	}
	return nil
}

// url is the endpoint URL for command on cam, with the wake option of a
// Woken or ControlWoken client.
func (c *Client) url(command, cam string) string {
	name, own := c.commandStream(cam)
	wake := c.wake
	if own && wake != "" {
		wake = "control"
	}
	u := fmt.Sprintf("%s/api/wyze/%s?src=%s", c.baseURL, command, url.QueryEscape(name))
	if wake != "" {
		u += "&wake=" + wake
	}
	return u
}

// postJSON marshals body (or sends empty), POSTs to
// {baseURL}/api/wyze/{command}?src={cam}, and maps the go2rtc response
// into the typed errors above. Callers should not use this directly;
// it's the common transport for every method above.
func (c *Client) postJSON(ctx context.Context, cam, command string, body any) error {
	if cam == "" {
		return errors.New("wyzectl: camera name required")
	}
	if command == "" {
		return errors.New("wyzectl: command required")
	}

	if _, own := c.commandStream(cam); own && c.wake == "" {
		c = c.ControlWoken()
	}

	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("wyzectl: marshal %s: %w", command, err)
		}
		payload = b
	}

	req, err := http.NewRequestWithContext(ctx, "POST", c.url(command, cam), bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("wyzectl: build %s: %w", command, err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.authUsername != "" && c.authPassword != "" {
		req.SetBasicAuth(c.authUsername, c.authPassword)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("wyzectl: %s %s: %w", command, cam, err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if err := mapStatus(resp.StatusCode, respBody, command, cam); err != nil {
		return err
	}
	c.log.Debug().Str("cam", cam).Str("cmd", command).Msg("wyze control sent")
	return nil
}

// mapStatus turns a go2rtc control response into the typed errors above.
func mapStatus(status int, body []byte, command, cam string) error {
	switch status {
	case http.StatusOK, http.StatusNoContent, http.StatusAccepted:
		return nil
	case http.StatusNotFound:
		// Two distinguishable causes for 404: unknown camera vs.
		// unknown endpoint. We look for "src" or "camera" in the
		// body — the fork's handler emits either when the stream
		// lookup fails; a bare "404 page not found" from net/http's
		// default mux (unknown endpoint) contains neither.
		if bytes.Contains(body, []byte("src")) || bytes.Contains(body, []byte("camera")) {
			return ErrCameraOffline
		}
		return ErrControlNotSupported
	case http.StatusNotImplemented:
		return fmt.Errorf("%w: %s %s: %s", ErrModelNotSupported, command, cam, strings.TrimSpace(string(body)))
	case http.StatusBadGateway:
		// The producer that go2rtc found is closing, as when a viewer
		// leaves the dashboard for a detail page.
		if bytes.Contains(body, []byte("use of closed network connection")) {
			return ErrCameraOffline
		}
		return fmt.Errorf("wyzectl: %s %s: %d %s", command, cam, status, strings.TrimSpace(string(body)))
	default:
		return fmt.Errorf("wyzectl: %s %s: %d %s", command, cam, status, strings.TrimSpace(string(body)))
	}
}
