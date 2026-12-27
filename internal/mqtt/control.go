package mqtt

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// cameraControl is the go2rtc fork surface used by MQTT. *wyzectl.Client
// implements it. Commands need a live TUTK producer. WebRTC and Gwell
// cameras do not have one. The camcmd.Local part sends settings.
type cameraControl interface {
	camcmd.Local
	TakePhoto(ctx context.Context, cam string) error
	RotateByAction(ctx context.Context, cam string, dir wyzectl.RotationDirection, speed uint8) error
	RotateByDegree(ctx context.Context, cam string, hDeg, vDeg int16, speed uint8) error
	SetPTZPosition(ctx context.Context, cam string, vertical uint8, horizontal uint16) error
	ResetRotation(ctx context.Context, cam string) error
	SetPanCruise(ctx context.Context, cam string, on bool) error
	GetCruisePoints(ctx context.Context, cam string) ([]wyzectl.CruisePoint, error)
	SetCruisePoints(ctx context.Context, cam string, points []wyzectl.CruisePoint) error
}

// SetCameraControl attaches the go2rtc control client. sirenEnabled
// gates set/alarm. Default is off.
func (c *Client) SetCameraControl(ctl cameraControl, sirenEnabled bool) {
	c.ctl = ctl
	c.sirenEnabled = sirenEnabled
	c.cmd = &camcmd.Sender{Log: c.log}
	if ctl != nil {
		c.cmd.Local = ctl
		if r, ok := ctl.(paramReader); ok {
			c.reader, c.wokenReader = r, r
		}
		if w, ok := ctl.(interface{ Woken() *wyzectl.Client }); ok {
			woken := w.Woken()
			c.cmd.Wake = woken
			c.wokenReader = woken
		}
		if w, ok := ctl.(interface{ ControlWoken() *wyzectl.Client }); ok {
			c.cmd.Light = w.ControlWoken()
		}
	}
	if c.wyzeAPI != nil {
		c.cmd.Cloud = c.wyzeAPI
	}
	if c.gwell != nil {
		c.cmd.Gwell = c.gwell
	}
	if c.lake != nil {
		c.cmd.Lake = c.lake
	}
}

// lakeControl controls a Lake camera through its live session. *lake.Remote
// has it.
type lakeControl interface {
	camcmd.Lake
	Step(ctx context.Context, cam string, dir wyzectl.RotationDirection, deg int) error
	GoToPoint(cam string, info wyzeapi.CameraInfo, n int) error
}

// SetLakeControl attaches the pan/tilt and the siren of the Lake cameras.
func (c *Client) SetLakeControl(l lakeControl) {
	c.lake = l
	if c.cmd != nil {
		c.cmd.Lake = l
	}
}

// liveStepDegrees is how far rotary_action turns a Lake or Gwell camera. A
// move with no end would run to the travel limit.
const liveStepDegrees = 15

// applyLakeSet runs the pan/tilt commands that a Lake camera takes.
func (c *Client) applyLakeSet(ctx context.Context, camName string, info wyzeapi.CameraInfo, property, raw string) {
	var err error
	switch property {
	case "rotary_action":
		dir, _, ok := parseRotaryAction(raw)
		if !ok {
			c.rejectPayload(camName, property, raw)
			return
		}
		err = c.lake.Step(ctx, camName, dir, liveStepDegrees)
	case "cruise_point":
		n, convErr := strconv.Atoi(strings.TrimSpace(raw))
		if convErr != nil || n < 1 {
			c.rejectPayload(camName, property, raw)
			return
		}
		if err = c.lake.GoToPoint(camName, info, n); err == nil {
			c.publish(fmt.Sprintf("%s/%s/cruise_point", c.topic, camName), strconv.Itoa(n), true)
		}
	default:
		c.log.Warn().Str("cam", camName).Str("property", property).Msg("a Lake camera does not take this command")
		return
	}
	if err != nil {
		c.log.Warn().Err(err).Str("cam", camName).Str("property", property).Msg("Lake pan/tilt failed")
	}
}

// gwellMover turns a Gwell camera through its live session. *gwellctl.Client
// has it.
type gwellMover interface {
	Step(ctx context.Context, mac string, dir wyzectl.RotationDirection, deg int) error
}

// applyGwellSet runs the pan/tilt command that a Gwell camera takes.
func (c *Client) applyGwellSet(ctx context.Context, camName, mac string, m gwellMover, property, raw string) {
	if property != "rotary_action" {
		c.log.Warn().Str("cam", camName).Str("property", property).Msg("a Gwell camera does not take this command")
		return
	}
	dir, _, ok := parseRotaryAction(raw)
	if !ok {
		c.rejectPayload(camName, property, raw)
		return
	}
	if err := m.Step(ctx, mac, dir, liveStepDegrees); err != nil {
		c.log.Warn().Err(err).Str("cam", camName).Str("property", property).Msg("Gwell pan/tilt failed")
	}
}

// SetGwellControl attaches gwell-proxy's settings and pan/tilt control.
func (c *Client) SetGwellControl(g camcmd.Gwell) {
	c.gwell = g
	if c.cmd != nil {
		c.cmd.Gwell = g
	}
}

// applySetting sends a camera setting through camcmd and publishes the
// value when it is applied. topic is the MQTT state topic name.
func (c *Client) applySetting(camName string, cam *camera.Camera, property, topic, raw string) {
	if c.cmd == nil {
		c.log.Warn().Str("cam", camName).Str("property", property).Msg("camera control client is not configured")
		return
	}
	if _, ok := camcmd.Parse(property, raw); !ok {
		c.rejectPayload(camName, property, raw)
		return
	}
	info := cam.GetInfo()
	target := camcmd.Target{Name: camName, Info: info, TUTK: cam.UsesTUTK(), LightStream: c.camMgr.LightStream(camName)}
	ctx := c.rootCtx
	if ctx == nil {
		ctx = context.Background()
	}
	c.runOrdered(camName, func() {
		err := c.cmd.Set(ctx, target, property, raw, func(publish string) {
			c.noteCloudSet(camName)
			c.publish(fmt.Sprintf("%s/%s/%s", c.topic, camName, topic), publish, true)
		})
		if err != nil {
			c.log.Warn().Err(err).Str("cam", camName).Str("property", property).Msg("camera setting failed")
			return
		}
		c.rereadIR(camName, property)
	})
}

func (c *Client) applyTutkSet(camName string, cam *camera.Camera, property, raw string) {
	ctx := c.rootCtx
	if ctx == nil {
		ctx = context.Background()
	}
	info := cam.GetInfo()
	if c.lake != nil && info.IsLakeStreamer() && info.IsPanCam() {
		c.applyLakeSet(ctx, camName, info, property, raw)
		return
	}
	if m, ok := c.gwell.(gwellMover); ok && cam.UsesGwell() && info.IsPanCam() {
		c.applyGwellSet(ctx, camName, info.MAC, m, property, raw)
		return
	}
	if c.ctl == nil {
		c.log.Warn().Str("cam", camName).Str("property", property).Msg("camera control client is not configured")
		return
	}
	if !cam.UsesTUTK() {
		c.log.Warn().Str("cam", camName).Str("property", property).Msg("command needs a live TUTK session")
		return
	}

	var err error
	switch property {
	case "take_photo":
		err = c.ctl.TakePhoto(ctx, camName)
	case "pan_cruise":
		if !info.IsPanCam() {
			c.log.Warn().Str("cam", camName).Msg("pan_cruise is only for pan cameras")
			return
		}
		on, ok := parseOnOff(raw)
		if !ok {
			c.rejectPayload(camName, property, raw)
			return
		}
		err = c.ctl.SetPanCruise(ctx, camName, on)
		if err == nil {
			c.publish(fmt.Sprintf("%s/%s/pan_cruise", c.topic, camName), onOffWord(on), true)
		}
	case "cruise_point":
		if !info.IsPanCam() {
			c.log.Warn().Str("cam", camName).Msg("cruise_point is only for pan cameras")
			return
		}
		n, convErr := strconv.Atoi(strings.TrimSpace(raw))
		if convErr != nil || n < 1 {
			c.rejectPayload(camName, property, raw)
			return
		}
		var points []wyzectl.CruisePoint
		points, err = c.ctl.GetCruisePoints(ctx, camName)
		if err != nil {
			break
		}
		if n > len(points) {
			c.log.Warn().Str("cam", camName).Int("point", n).Int("stored", len(points)).Msg("cruise point not stored on the camera")
			return
		}
		p := points[n-1]
		err = c.ctl.SetPTZPosition(ctx, camName, p.Vertical, p.Horizontal)
		if err == nil {
			c.publish(fmt.Sprintf("%s/%s/cruise_point", c.topic, camName), strconv.Itoa(n), true)
		}
	case "cruise_points":
		if !info.IsPanCam() {
			c.log.Warn().Str("cam", camName).Msg("cruise_points is only for pan cameras")
			return
		}
		var points []wyzectl.CruisePoint
		if json.Unmarshal([]byte(raw), &points) != nil {
			c.rejectPayload(camName, property, raw)
			return
		}
		err = c.ctl.SetCruisePoints(ctx, camName, points)
		if err == nil {
			c.publishCruisePoints(camName, points)
		}
	case "rotary_action":
		if !info.IsPanCam() {
			c.log.Warn().Str("cam", camName).Msg("rotary_action is only for pan cameras")
			return
		}
		dir, speed, ok := parseRotaryAction(raw)
		if !ok {
			c.rejectPayload(camName, property, raw)
			return
		}
		err = c.ctl.RotateByAction(ctx, camName, dir, speed)
	case "rotary_degree":
		if !info.IsPanCam() {
			c.log.Warn().Str("cam", camName).Msg("rotary_degree is only for pan cameras")
			return
		}
		if dir, speed, ok := parseRotaryAction(raw); ok && !strings.Contains(raw, ",") {
			err = c.ctl.RotateByAction(ctx, camName, dir, speed)
			break
		}
		h, v, speed, ok := parseRotaryDegree(raw)
		if !ok {
			c.rejectPayload(camName, property, raw)
			return
		}
		err = c.ctl.RotateByDegree(ctx, camName, h, v, speed)
	case "ptz_position":
		if !info.IsPanCam() {
			c.log.Warn().Str("cam", camName).Msg("ptz_position is only for pan cameras")
			return
		}
		vertical, horizontal, ok := parsePTZPosition(raw)
		if !ok {
			c.rejectPayload(camName, property, raw)
			return
		}
		err = c.ctl.SetPTZPosition(ctx, camName, vertical, horizontal)
	case "reset_rotation":
		if !info.IsPanCam() {
			c.log.Warn().Str("cam", camName).Msg("reset_rotation is only for pan cameras")
			return
		}
		err = c.ctl.ResetRotation(ctx, camName)
	default:
		return
	}
	c.logControlErr(camName, property, err)
}

func (c *Client) rejectPayload(camName, property, raw string) {
	c.log.Warn().Str("cam", camName).Str("property", property).Str("value", raw).Msg("invalid MQTT control payload")
}

func (c *Client) logControlErr(camName, property string, err error) {
	if err == nil {
		c.log.Debug().Str("cam", camName).Str("property", property).Msg("TUTK control sent")
		return
	}
	ev := c.log.Warn().Str("cam", camName).Str("property", property).Err(err)
	switch {
	case err == wyzectl.ErrCameraOffline:
		ev.Msg("camera has no live TUTK session")
	case err == wyzectl.ErrControlNotSupported:
		ev.Msg("go2rtc build has no this control endpoint")
	default:
		c.log.Error().Str("cam", camName).Str("property", property).Err(err).Msg("TUTK control failed")
	}
}

func onOffWord(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func parseOnOff(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "on", "true":
		return true, true
	case "0", "2", "off", "false":
		return false, true
	default:
		return false, false
	}
}

func parseRotaryAction(raw string) (wyzectl.RotationDirection, uint8, bool) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(raw)), ",")
	if len(parts) == 0 || parts[0] == "" {
		return 0, 0, false
	}
	var dir wyzectl.RotationDirection
	switch strings.TrimSpace(parts[0]) {
	case "1", "left":
		dir = wyzectl.RotationLeft
	case "2", "right":
		dir = wyzectl.RotationRight
	case "3", "up":
		dir = wyzectl.RotationUp
	case "4", "down":
		dir = wyzectl.RotationDown
	default:
		return 0, 0, false
	}
	speed := uint8(50)
	if len(parts) > 1 {
		n, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil || n < 0 || n > 255 {
			return 0, 0, false
		}
		speed = uint8(n)
	}
	return dir, speed, true
}

func parseRotaryDegree(raw string) (int16, int16, uint8, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ",")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, 0, 0, false
	}
	h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	v, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil {
		return 0, 0, 0, false
	}
	if h < -32768 || h > 32767 || v < -32768 || v > 32767 {
		return 0, 0, 0, false
	}
	speed := uint8(50)
	if len(parts) == 3 {
		n, err := strconv.Atoi(strings.TrimSpace(parts[2]))
		if err != nil || n < 0 || n > 255 {
			return 0, 0, 0, false
		}
		speed = uint8(n)
	}
	return int16(h), int16(v), speed, true
}

func parsePTZPosition(raw string) (uint8, uint16, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ",")
	if len(parts) != 2 {
		return 0, 0, false
	}
	v, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || v < 0 || v > 255 || h < 0 || h > 65535 {
		return 0, 0, false
	}
	return uint8(v), uint16(h), true
}

// publishCruisePoints publishes the camera's cruise points as a JSON list
// on the cruise_points state topic.
func (c *Client) publishCruisePoints(camName string, points []wyzectl.CruisePoint) {
	if points == nil {
		points = []wyzectl.CruisePoint{}
	}
	b, err := json.Marshal(points)
	if err != nil {
		return
	}
	c.publish(fmt.Sprintf("%s/%s/cruise_points", c.topic, camName), string(b), true)
}
