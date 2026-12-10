package wyzeapi

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/tutk"
	tutkdtls "github.com/AlexxIT/go2rtc/pkg/tutk/dtls"
)

const (
	ptzAuthRequest   uint16 = 10000
	ptzAuthChallenge        = 10001
	ptzAuthResponse  uint16 = 10002
	ptzAuthResult           = 10003
	ptzMoveAction    uint16 = 11002
	ptzMoveResult           = 11003
	ptzGetPosition   uint16 = 11006
	ptzPosition      uint16 = 11007
	ptzGetCruise     uint16 = 11010
	ptzCruise        uint16 = 11011
	ptzSetCruise     uint16 = 11012
	ptzSetCruiseAck         = 11013
	ptzSetPosition   uint16 = 11018
	ptzPositionAck          = 11019
	// MaxCruisePoints is the number of numbered positions supported by Pan cameras.
	MaxCruisePoints = 4

	ptzStopDiscoveryRetries    = 1
	ptzStopDiscoveryRetryDelay = 200 * time.Millisecond
	// ptzActionTimeout bounds how long a single protocol frame waits for its reply.
	// go2rtc retransmits the frame once a second while waiting, so a timeout means
	// the action was pushed at least ptzActionTimeout seconds and the camera may be
	// moving: the caller must assume the worst and arm the auto-stop.
	ptzActionTimeout = 5 * time.Second
)

var ptzDiagnosticSequence atomic.Uint64

type PTZDelivery string

const (
	PTZDeliveryAcknowledged PTZDelivery = "acknowledged"
	PTZDeliveryNotSent      PTZDelivery = "not_sent"
	PTZDeliveryUnknown      PTZDelivery = "unknown"
)

// PTZError records whether a PTZ action was sent when an operation failed.
type PTZError struct {
	Delivery PTZDelivery
	Err      error
}

func (e *PTZError) Error() string {
	return e.Err.Error()
}

func (e *PTZError) Unwrap() error {
	return e.Err
}

// PTZDeliveryForError reports not_sent only when the failure occurred before
// the requested PTZ action could be written. Other errors are conservatively
// classified as unknown.
func PTZDeliveryForError(err error) PTZDelivery {
	var ptzErr *PTZError
	if errors.As(err, &ptzErr) {
		return ptzErr.Delivery
	}
	return PTZDeliveryUnknown
}

// CruisePoint is a camera-stored position and its cruise dwell time.
type CruisePoint struct {
	Vertical    int `json:"vertical"`
	Horizontal  int `json:"horizontal"`
	WaitSeconds int `json:"wait_seconds"`
}

// ParsePTZDirection maps the public direction names to the TUTK action values.
func ParsePTZDirection(direction string) (horizontal, vertical byte, err error) {
	switch strings.ToLower(strings.TrimSpace(direction)) {
	case "left":
		return 1, 0, nil
	case "right":
		return 2, 0, nil
	case "up":
		return 0, 1, nil
	case "down":
		return 0, 2, nil
	case "stop":
		return 0, 0, nil
	default:
		return 0, 0, fmt.Errorf("invalid PTZ direction %q", direction)
	}
}

// MovePTZ sends a directional action over the camera's live TUTK control connection.
func (c *Client) MovePTZ(cam CameraInfo, direction string) error {
	return c.MovePTZAttempt(cam, direction, "")
}

// MovePTZAttempt is MovePTZ with an explicit attempt id for the opt-in transport
// trace (PTZ_TRACE). Callers that want to tie one Home Assistant or WebUI press to
// its stage records pass their own id; ids never contain camera identifiers.
//
// A movement arms the bounded auto-stop (PTZ_AUTO_STOP) as soon as the action has
// reached the camera, and the control connection is held open across the dwell so
// the stop rides the same channel. That is what makes a lost release recoverable:
// the release is the one frame the camera can drop with nothing left to retry it.
func (c *Client) MovePTZAttempt(cam CameraInfo, direction, attemptID string) error {
	horizontal, vertical, err := ParsePTZDirection(direction)
	if err != nil {
		return &PTZError{Delivery: PTZDeliveryNotSent, Err: err}
	}
	trace := newPTZTrace(cam, direction, attemptID)
	stop := horizontal == 0 && vertical == 0
	opts := &ptzControlOptions{
		trace:   trace,
		command: ptzMoveAction,
		// STOP is the recovery action, so it gets the bounded discovery retry;
		// movements never do (see ptzStopDiscoveryRetries).
		retryDiscovery: stop,
		isStop:         stop,
		autoStop:       !stop,
		hold:           c.ptzSessionHold(),
	}
	err = c.ptzControl(cam, opts, func(conn ptzConn) error {
		return sendPTZMove(conn, horizontal, vertical, opts, trace)
	})
	trace.result(err)
	return err
}

// GetCruisePoints reads the camera's configured cruise positions.
func (c *Client) GetCruisePoints(cam CameraInfo) ([]CruisePoint, error) {
	var points []CruisePoint
	err := c.ptzControl(cam, &ptzControlOptions{hold: c.ptzSessionHold()}, func(conn ptzConn) error {
		message, err := conn.WriteAndWaitIOCtrl(encodePTZMessage(ptzGetCruise, nil), matchesPTZMessage(ptzCruise), ptzActionTimeout)
		if err != nil {
			return fmt.Errorf("get PTZ cruise points: %w", err)
		}
		payload, err := ptzResponsePayload(message, ptzCruise)
		if err != nil {
			return err
		}
		points, err = parseCruisePoints(payload)
		return err
	})
	return points, err
}

// SaveCruisePoint stores the current camera position in a one-based slot.
// New points must be added sequentially so no configured slots are displaced.
func (c *Client) SaveCruisePoint(cam CameraInfo, slot int) error {
	if slot < 1 || slot > MaxCruisePoints {
		return fmt.Errorf("cruise point must be between 1 and %d", MaxCruisePoints)
	}
	return c.ptzControl(cam, &ptzControlOptions{hold: c.ptzSessionHold()}, func(conn ptzConn) error {
		positionMessage, err := conn.WriteAndWaitIOCtrl(encodePTZMessage(ptzGetPosition, ptzTimestamp()), matchesPTZMessage(ptzPosition), ptzActionTimeout)
		if err != nil {
			return fmt.Errorf("get current PTZ position: %w", err)
		}
		positionPayload, err := ptzResponsePayload(positionMessage, ptzPosition)
		if err != nil {
			return err
		}
		position, err := parsePTZPosition(positionPayload)
		if err != nil {
			return err
		}

		pointsMessage, err := conn.WriteAndWaitIOCtrl(encodePTZMessage(ptzGetCruise, nil), matchesPTZMessage(ptzCruise), ptzActionTimeout)
		if err != nil {
			return fmt.Errorf("get PTZ cruise points: %w", err)
		}
		pointsPayload, err := ptzResponsePayload(pointsMessage, ptzCruise)
		if err != nil {
			return err
		}
		points, err := parseCruisePoints(pointsPayload)
		if err != nil {
			return err
		}
		if slot > len(points)+1 {
			return fmt.Errorf("cruise points must be configured sequentially; next available slot is %d", len(points)+1)
		}
		point := CruisePoint{Vertical: position.Vertical, Horizontal: position.Horizontal, WaitSeconds: 10}
		if slot <= len(points) {
			if wait := points[slot-1].WaitSeconds; wait >= 10 {
				point.WaitSeconds = wait
			}
			points[slot-1] = point
		} else {
			points = append(points, point)
		}
		if err := validateCruisePoints([]CruisePoint{point}); err != nil {
			return err
		}
		if _, err := conn.WriteAndWaitIOCtrl(encodePTZMessage(ptzSetCruise, encodeCruisePoints(points)), matchesPTZMessage(ptzSetCruiseAck), ptzActionTimeout); err != nil {
			return fmt.Errorf("save PTZ cruise point: %w", err)
		}
		return nil
	})
}

// GoToCruisePoint moves the camera to a one-based configured cruise point.
func (c *Client) GoToCruisePoint(cam CameraInfo, slot int) error {
	if slot < 1 || slot > MaxCruisePoints {
		return fmt.Errorf("cruise point must be between 1 and %d", MaxCruisePoints)
	}
	return c.ptzControl(cam, &ptzControlOptions{hold: c.ptzSessionHold()}, func(conn ptzConn) error {
		message, err := conn.WriteAndWaitIOCtrl(encodePTZMessage(ptzGetCruise, nil), matchesPTZMessage(ptzCruise), ptzActionTimeout)
		if err != nil {
			return fmt.Errorf("get PTZ cruise points: %w", err)
		}
		payload, err := ptzResponsePayload(message, ptzCruise)
		if err != nil {
			return err
		}
		points, err := parseCruisePoints(payload)
		if err != nil {
			return err
		}
		if slot > len(points) {
			return fmt.Errorf("cruise point %d is not configured", slot)
		}
		if _, err := conn.WriteAndWaitIOCtrl(encodePTZMessage(ptzSetPosition, encodePTZPosition(points[slot-1])), matchesPTZMessage(ptzPositionAck), ptzActionTimeout); err != nil {
			return fmt.Errorf("move to PTZ cruise point %d: %w", slot, err)
		}
		return nil
	})
}

// ptzConn is the transport surface the PTZ protocol needs from a control
// connection. Production uses the pinned go2rtc DTLS connection; tests inject a
// fake through ptzDial so every stage (P2P discovery, session start, auth,
// action write, ack) can be driven without a camera on the network.
type ptzConn interface {
	AVClientStart(timeout time.Duration) error
	WriteAndWaitIOCtrl(payload []byte, match func([]byte) bool, timeout time.Duration) ([]byte, error)
	Close() error
}

// ptzDial opens one TUTK control connection. diagnosticID comes from the
// PTZ_TUTK_DISCOVERY_DEBUG opt-in and only selects the go2rtc dialer that logs
// discovery attempts; it never carries credentials.
var ptzDial = func(cam CameraInfo, diagnosticID string) (ptzConn, error) {
	authKey := string(tutkdtls.CalculateAuthKey(cam.ENR, cam.MAC))
	if diagnosticID != "" {
		return tutkdtls.DialDTLSWithDiagnostics(cam.LanIP, 0, cam.P2PID, authKey, cam.ENR, false, diagnosticID)
	}
	return tutkdtls.DialDTLS(cam.LanIP, 0, cam.P2PID, authKey, cam.ENR, false)
}

// ptzControlOptions describes one PTZ operation and what may happen to the
// camera's live control connection afterwards.
type ptzControlOptions struct {
	trace   *ptzTrace
	command uint16

	// retryDiscovery is the one bounded hole-punch retry (ptzStopDiscoveryRetries)
	// that only a stop may take. A movement never gets it: a second attempt would
	// be a second, unbounded push on the camera.
	retryDiscovery bool
	// isStop marks an explicit stop from an operator. It cancels any pending dwell,
	// so the operator's intent always wins over the timer.
	isStop bool
	// isAutoStop marks the dwell timer's own stop, which must not be mistaken for
	// an operator stop.
	isAutoStop bool
	// autoStop asks for the bounded dwell to be armed when this action reaches the
	// camera, so one press can never run the camera indefinitely.
	autoStop bool
	// hold is how long the connection stays reusable after the action.
	hold time.Duration

	// sent records that an action frame actually reached the camera (written, or
	// retransmitted by go2rtc while waiting for the reply). It is what separates
	// "the camera may be moving: hold the connection and stop it" from "nothing
	// happened: tear the connection down".
	sent bool
	// armed records that the dwell is already scheduled; arming also stretched the
	// pin window past the dwell.
	armed bool

	diagnosticID string
}

// ptzAction is the protocol work performed once a control connection is live.
type ptzAction func(conn ptzConn) error

// ptzControl runs one PTZ operation for a camera, reusing the live control
// connection when it is inside its hold window and dialling a fresh one otherwise.
// Operations are serialised per camera, which the transport requires: go2rtc
// matches replies on one shared channel per connection, so two operations in
// flight would steal each other's replies.
func (c *Client) ptzControl(cam CameraInfo, opts *ptzControlOptions, action ptzAction) error {
	if opts == nil {
		opts = &ptzControlOptions{}
	}
	if err := ptzGateError(cam, opts.trace); err != nil {
		return err
	}
	session := c.ptzSessionFor(cam.MAC)
	session.mu.Lock()
	defer session.mu.Unlock()
	return c.ptzControlLocked(session, cam, opts, action)
}

// ptzGateError rejects cameras that cannot take a TUTK PTZ command before any
// connection work is attempted. The gate is recorded in the trace so a missing
// LAN IP or credential shows up as the reason instead of an empty timeline.
func ptzGateError(cam CameraInfo, trace *ptzTrace) error {
	if !cam.SupportsPTZ() {
		trace.gate(PTZDetailUnsupportedModel)
		return &PTZError{Delivery: PTZDeliveryNotSent, Err: fmt.Errorf("camera model %s does not support TUTK PTZ", cam.Model)}
	}
	if net.ParseIP(cam.LanIP) == nil {
		trace.gate(PTZDetailNoLANIP)
		return &PTZError{Delivery: PTZDeliveryNotSent, Err: fmt.Errorf("camera %s has no usable LAN IP for PTZ", cam.Name)}
	}
	if cam.P2PID == "" || cam.ENR == "" || cam.MAC == "" {
		trace.gate(PTZDetailMissingCredentials)
		return &PTZError{Delivery: PTZDeliveryNotSent, Err: fmt.Errorf("camera %s is missing TUTK credentials for PTZ", cam.Name)}
	}
	return nil
}

// ptzControlLocked is ptzControl with the camera's session lock already held. The
// dwell timer runs under that same lock, so a stop can never interleave between a
// movement and the arming of its dwell.
func (c *Client) ptzControlLocked(session *ptzSession, cam CameraInfo, opts *ptzControlOptions, action ptzAction) error {
	if opts.isStop {
		// An explicit stop wins over a pending dwell. Bumping the generation also
		// cancels a dwell timer that had already fired and is queued behind this
		// operation on the session lock, so an operator's STOP cannot be followed
		// moments later by a stale auto-stop.
		session.disarm()
	}

	if conn, warm := session.live(time.Now()); warm {
		// Reuse skips hole-punching, the DTLS handshake and auth entirely. This is
		// the fix: the release of a hold no longer depends on fresh hole-punching
		// getting through a camera that is busy serving its own stream. The stages
		// are still recorded, as reused, so a trace distinguishes a fast release
		// from one that had to dial.
		started := time.Now()
		opts.trace.reused(PTZStageP2PConnection, started)
		opts.trace.reused(PTZStageDTLSSession, started)
		opts.trace.reused(PTZStageAuthExchange, started)

		err := action(conn)
		c.ptzArmLocked(session, cam, opts)
		if opts.armed || err == nil || opts.sent {
			// Either the reply came back, or the frame reached the camera and only
			// the reply is missing. The channel is healthy; redialling would add a
			// hole-punching flood and change nothing.
			return c.ptzSettleLocked(session, opts, err)
		}
		// Nothing was written over this connection, so it is stale (the camera freed
		// its slot, or the network moved). Drop it and give a stop its one retry.
		session.close()
		if !opts.retryDiscovery {
			return c.ptzSettleLocked(session, opts, err)
		}
	}
	// A fresh dial settles the session the same way: the connection it leaves behind
	// is either pinned for the release that follows or closed. The dwell is armed
	// here as well, otherwise the very first press of a session - the common case -
	// would run the camera with nothing scheduled to stop it.
	dialErr := c.ptzDialLocked(session, cam, opts, action)
	c.ptzArmLocked(session, cam, opts)
	return c.ptzSettleLocked(session, opts, dialErr)
}

// ptzSettleLocked leaves the session in a defined state after an attempt: pinned
// for reuse when an action reached the camera, closed otherwise. go2rtc sends no
// AV logout, so closing here is what frees the camera-side session slot that
// otherwise lingers until the camera's own timeout.
func (c *Client) ptzSettleLocked(session *ptzSession, opts *ptzControlOptions, actionErr error) error {
	err := actionErr
	if err != nil {
		var ptzErr *PTZError
		if !errors.As(err, &ptzErr) {
			err = &PTZError{Delivery: PTZDeliveryUnknown, Err: opts.withDiagnostics(err)}
		}
	}
	switch {
	case opts.armed:
		// arm already pinned the connection past the dwell, which is what lets the
		// stop ride the same connection instead of needing fresh hole-punching.
	case opts.hold > 0 && opts.sent:
		session.pin(opts.hold, time.Now())
	default:
		session.close()
	}
	return err
}

// ptzArmLocked arms the bounded dwell for a movement that reached the camera: the
// camera will be stopped after PTZ_AUTO_STOP even if the release is lost. The pin
// window is stretched past the dwell in the same step so the timer is guaranteed
// to find a live connection rather than losing a race with the idle close.
func (c *Client) ptzArmLocked(session *ptzSession, cam CameraInfo, opts *ptzControlOptions) {
	if !opts.autoStop || !opts.sent || session.conn == nil {
		return
	}
	dwell := c.ptzAutoStop()
	if dwell <= 0 {
		return
	}
	session.arm(cam, dwell, opts.trace, time.Now())
	opts.armed = true
}

// withDiagnostics tags an error with the hole-punching diagnostics id when
// PTZ_TUTK_DISCOVERY_DEBUG is enabled.
func (o *ptzControlOptions) withDiagnostics(err error) error {
	if err == nil || o.diagnosticID == "" {
		return err
	}
	return fmt.Errorf("PTZ diagnostic_id=%s: %w", o.diagnosticID, err)
}

// sendPTZMove writes one K11002 action and records the stages. A write that timed
// out still counts as sent: go2rtc retransmits the frame while it waits, so the
// camera very likely holds the action and may be moving.
func sendPTZMove(conn ptzConn, horizontal, vertical byte, opts *ptzControlOptions, trace *ptzTrace) error {
	started := time.Now()
	message, err := conn.WriteAndWaitIOCtrl(encodePTZMessage(ptzMoveAction, []byte{horizontal, vertical, 5}), matchesPTZMessage(ptzMoveResult), ptzActionTimeout)
	trace.stage(PTZStageActionWrite, err == nil || isPTZResponseTimeout(err), ptzActionDetail(err), started)
	if err != nil {
		opts.sent = isPTZResponseTimeout(err)
		trace.ack(PTZStageAckReceived, false, PTZDetailAbsent, classifyPTZAck(message, ptzMoveResult), message, started)
		return fmt.Errorf("send PTZ action: %w", err)
	}
	opts.sent = true
	trace.ack(PTZStageAckReceived, true, PTZDetailOK, classifyPTZAck(message, ptzMoveResult), message, started)
	return nil
}

// ptzDialLocked dials a fresh control connection and leaves it in the session,
// authenticated and ready for the next operation, so a release does not have to
// open a second P2P channel (which would take another camera-side slot and could
// land on a different port than the last one). trace may be nil. Every dial
// failure closes the session: a half-open connection cannot be reused, and leaving
// it registered would hide the next attempt.
func (c *Client) ptzDialLocked(session *ptzSession, cam CameraInfo, opts *ptzControlOptions, action ptzAction) error {
	retryDiscovery, trace := opts.retryDiscovery, opts.trace

	debug := os.Getenv("PTZ_TUTK_DISCOVERY_DEBUG") == "true"
	diagnosticID := ""
	withDiagnosticID := func(err error) error {
		if err != nil && diagnosticID != "" {
			return fmt.Errorf("PTZ diagnostic_id=%s: %w", diagnosticID, err)
		}
		return err
	}

	// Each attempt is a fresh P2P discovery + DTLS handshake + AV login, so a
	// dial failure is classified per attempt: "discovery timeout" means the
	// camera never answered hole-punching, anything else is a transport error.
	operationID := ""
	if debug {
		operationID = fmt.Sprintf("ptz-%d", ptzDiagnosticSequence.Add(1))
	}
	attempt := 0
	dialStart := time.Now()
	conn, err := dialPTZWithDiscoveryRetry(func() (ptzConn, error) {
		attempt++
		if trace != nil {
			trace.attemptNo = attempt
		}
		if debug {
			diagnosticID = operationID
			if attempt > 1 {
				diagnosticID = fmt.Sprintf("%s-retry-%d", operationID, attempt-1)
			}
		}
		start := time.Now()
		conn, err := ptzDial(cam, diagnosticID)
		trace.stage(PTZStageP2PConnection, err == nil, ptzDialDetail(err), start)
		return conn, err
	}, retryDiscovery)
	if err != nil {
		trace.stage(PTZStageDTLSSession, false, PTZDetailNotAttempted, dialStart)
		return &PTZError{
			Delivery: PTZDeliveryNotSent,
			Err:      withDiagnosticID(fmt.Errorf("connect for PTZ: %w", err)),
		}
	}
	if err := conn.AVClientStart(5 * time.Second); err != nil {
		trace.stage(PTZStageDTLSSession, false, PTZDetailChannelStart, dialStart)
		_ = conn.Close()
		return &PTZError{
			Delivery: PTZDeliveryNotSent,
			Err:      withDiagnosticID(fmt.Errorf("start TUTK control channel: %w", err)),
		}
	}
	trace.stage(PTZStageDTLSSession, true, PTZDetailOK, dialStart)
	if err := authenticatePTZ(conn, cam.ENR); err != nil {
		trace.stage(PTZStageAuthExchange, false, ptzAuthDetail(err), dialStart)
		_ = conn.Close()
		return &PTZError{Delivery: PTZDeliveryNotSent, Err: withDiagnosticID(err)}
	}
	trace.stage(PTZStageAuthExchange, true, PTZDetailOK, dialStart)

	// The connection is not closed here: it is handed to the session so the release
	// of a hold, and the auto-stop, can reuse it instead of hole-punching again.
	// ptzSettleLocked decides whether it ends up pinned or closed.
	session.conn = conn
	session.created = time.Now()
	opts.diagnosticID = diagnosticID

	return action(conn)
}

func dialPTZWithDiscoveryRetry(dial func() (ptzConn, error), retryDiscovery bool) (ptzConn, error) {
	for attempt := 0; ; attempt++ {
		conn, err := dial()
		if err == nil || !retryDiscovery || attempt >= ptzStopDiscoveryRetries || !isPTZDiscoveryTimeout(err) {
			return conn, err
		}
		time.Sleep(ptzStopDiscoveryRetryDelay)
	}
}

func isPTZDiscoveryTimeout(err error) bool {
	// Pinned go2rtc v1.9.14 returns this plain error before the PTZ action can be sent.
	return err != nil && err.Error() == "discovery timeout"
}

func ptzTimestamp() []byte {
	payload := make([]byte, 4)
	binary.LittleEndian.PutUint32(payload, uint32(time.Now().Unix()))
	return payload
}

func parsePTZPosition(payload []byte) (CruisePoint, error) {
	if len(payload) != 7 {
		return CruisePoint{}, fmt.Errorf("invalid PTZ position response length %d", len(payload))
	}
	return CruisePoint{
		Vertical:   int(payload[4]),
		Horizontal: int(binary.LittleEndian.Uint16(payload[5:7])),
	}, nil
}

func parseCruisePoints(payload []byte) ([]CruisePoint, error) {
	if len(payload) == 0 {
		return nil, fmt.Errorf("empty PTZ cruise points response")
	}
	count := int(payload[0])
	if count > MaxCruisePoints || len(payload) != 1+count*4 {
		return nil, fmt.Errorf("invalid PTZ cruise points response")
	}
	points := make([]CruisePoint, count)
	for i := range points {
		offset := 1 + i*4
		points[i] = CruisePoint{
			Vertical:    int(payload[offset]),
			Horizontal:  int(binary.LittleEndian.Uint16(payload[offset+1 : offset+3])),
			WaitSeconds: int(payload[offset+3]),
		}
	}
	return points, nil
}

func validateCruisePoints(points []CruisePoint) error {
	if len(points) > MaxCruisePoints {
		return fmt.Errorf("a camera can store at most %d cruise points", MaxCruisePoints)
	}
	for i, point := range points {
		if point.Vertical < 0 || point.Vertical > 40 || point.Horizontal < 0 || point.Horizontal > 350 || point.WaitSeconds < 10 || point.WaitSeconds > 255 {
			return fmt.Errorf("invalid PTZ cruise point %d", i+1)
		}
	}
	return nil
}

func encodeCruisePoints(points []CruisePoint) []byte {
	payload := make([]byte, 1+len(points)*4)
	payload[0] = byte(len(points))
	for i, point := range points {
		offset := 1 + i*4
		payload[offset] = byte(point.Vertical)
		binary.LittleEndian.PutUint16(payload[offset+1:offset+3], uint16(point.Horizontal))
		payload[offset+3] = byte(point.WaitSeconds)
	}
	return payload
}

func encodePTZPosition(point CruisePoint) []byte {
	payload := make([]byte, 7)
	binary.LittleEndian.PutUint32(payload, uint32(time.Now().UnixMilli()%1_000_000_000))
	payload[4] = byte(point.Vertical)
	binary.LittleEndian.PutUint16(payload[5:7], uint16(point.Horizontal))
	return payload
}

func authenticatePTZ(conn ptzConn, enr string) error {
	challengeMessage, err := conn.WriteAndWaitIOCtrl(
		encodePTZMessage(ptzAuthRequest, []byte(`{"cameraInfo":{"audioEncoderList":[137,138,140]}}`)),
		matchesPTZMessage(ptzAuthChallenge),
		5*time.Second,
	)
	if err != nil {
		return fmt.Errorf("request TUTK authentication challenge: %w", err)
	}

	challengePayload, err := ptzMessagePayload(challengeMessage)
	if err != nil {
		return err
	}
	if len(challengePayload) < 17 {
		return fmt.Errorf("TUTK authentication challenge is too short")
	}
	challengeResponse, err := ptzChallengeResponse(challengePayload[1:17], enr, challengePayload[0])
	if err != nil {
		return err
	}

	authPayload := make([]byte, 22)
	copy(authPayload, challengeResponse)
	if _, err := rand.Read(authPayload[16:20]); err != nil {
		return fmt.Errorf("create TUTK session id: %w", err)
	}

	if _, err := conn.WriteAndWaitIOCtrl(
		encodePTZMessage(ptzAuthResponse, authPayload),
		matchesPTZMessage(ptzAuthResult),
		5*time.Second,
	); err != nil {
		return fmt.Errorf("authenticate TUTK control channel: %w", err)
	}
	return nil
}

func ptzChallengeResponse(challenge []byte, enr string, status byte) ([]byte, error) {
	var key []byte
	switch status {
	case 1:
		key = []byte("FFFFFFFFFFFFFFFF")
	case 3:
		if len(enr) < 16 {
			return nil, fmt.Errorf("TUTK authentication requires a 16-character ENR")
		}
		key = []byte(enr[:16])
	case 6:
		if len(enr) < 32 {
			return nil, fmt.Errorf("TUTK authentication requires a 32-character ENR")
		}
		challenge = tutk.XXTEADecryptVar(challenge, []byte(enr[:16]))
		key = []byte(enr[16:32])
	default:
		return nil, fmt.Errorf("unsupported TUTK authentication status %d", status)
	}

	response := tutk.XXTEADecryptVar(challenge, key)
	if len(response) < 16 {
		return nil, fmt.Errorf("invalid TUTK authentication challenge")
	}
	return response[:16], nil
}

func encodePTZMessage(command uint16, payload []byte) []byte {
	message := make([]byte, 16+len(payload))
	copy(message, "HL")
	message[2] = 5
	binary.LittleEndian.PutUint16(message[4:6], command)
	binary.LittleEndian.PutUint16(message[6:8], uint16(len(payload)))
	copy(message[16:], payload)
	return message
}

func matchesPTZMessage(command uint16) func([]byte) bool {
	return func(message []byte) bool {
		message = findPTZMessage(message)
		return len(message) >= 16 &&
			binary.LittleEndian.Uint16(message[4:6]) == command
	}
}

func findPTZMessage(message []byte) []byte {
	if len(message) >= 16 && string(message[:2]) == "HL" {
		return message
	}
	for i := 32; i+16 <= len(message); i++ {
		if message[i] == 'H' && message[i+1] == 'L' {
			return message[i:]
		}
	}
	return nil
}

func ptzMessagePayload(message []byte) ([]byte, error) {
	return ptzResponsePayload(message, ptzAuthChallenge)
}

func ptzResponsePayload(message []byte, command uint16) ([]byte, error) {
	message = findPTZMessage(message)
	if !matchesPTZMessage(command)(message) {
		return nil, fmt.Errorf("invalid TUTK response for command %d", command)
	}
	length := int(binary.LittleEndian.Uint16(message[6:8]))
	if length > len(message)-16 {
		return nil, fmt.Errorf("truncated TUTK response for command %d", command)
	}
	return message[16 : 16+length], nil
}
