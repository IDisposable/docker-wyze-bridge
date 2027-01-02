package mqtt

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// paramReader reads a camera's settings over its local TUTK session.
// *wyzectl.Client has it.
type paramReader interface {
	GetParams(ctx context.Context, cam string) (map[string]any, error)
	GetVideoParam(ctx context.Context, cam string) (wyzectl.VideoParam, error)
	GetIRRange(ctx context.Context, cam string) (wyzectl.IRRange, error)
	GetNightTrigger(ctx context.Context, cam string) (wyzectl.NightTrigger, error)
	GetLight(ctx context.Context, cam string) (wyzectl.LightInfo, error)
	GetCard(ctx context.Context, cam string) (wyzectl.Card, error)
}

// paramFormat turns a K10020 or K10050 value into the payload of the
// state topic, the same payload the set handler publishes. ok is false
// for a value the topic does not take.
type paramFormat func(n int) (string, bool)

// paramTopic is one K10020 param_info id.
type paramTopic struct {
	topic  string
	format paramFormat
}

// paramTopics maps the K10020 param_info ids to state topics.
var paramTopics = map[string]paramTopic{
	"1":  {"status_light", switchParam},
	"2":  {"night_vision", nightVisionParam},
	"3":  {"bitrate", numberParam},
	"4":  {"res", numberParam},
	"5":  {"fps", numberParam},
	"6":  {"hor_flip", flipParam},
	"7":  {"ver_flip", flipParam},
	"13": {"motion_detection", switchParam},
	"21": {"motion_tagging", switchParam},
	"50": {"irled", switchParam},
}

func switchParam(n int) (string, bool) {
	return onOffWord(n == 1), n == 1 || n == 2
}

// flipParam: 1 is the normal picture, 2 is flipped.
func flipParam(n int) (string, bool) {
	return onOffWord(n == 2), n == 1 || n == 2
}

func nightVisionParam(n int) (string, bool) {
	if n < 1 || n > 3 {
		return "", false
	}
	return wyzectl.NightVisionMode(n).String(), true
}

func numberParam(n int) (string, bool) {
	if n < 1 {
		return "", false
	}
	return strconv.Itoa(n), true
}

// paramInt reads a JSON number or numeric string.
func paramInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), x == float64(int(x))
	case string:
		n, err := strconv.Atoi(x)
		return n, err == nil
	}
	return 0, false
}

// paramPollInterval is how often the poller reads a camera that has a
// live session.
const paramPollInterval = time.Minute

// readParams reads cam's settings with r and publishes each one on its
// state topic. Bitrate and resolution come from K10050 when K10020
// leaves them out, as some firmware does.
func (c *Client) readParams(ctx context.Context, r paramReader, camName string) error {
	params, err := r.GetParams(ctx, camName)
	if err != nil {
		return err
	}
	hasRange := c.readIRRange(ctx, r, camName)
	c.readNightTrigger(ctx, r, camName)
	c.readLight(ctx, r, camName)
	c.readCard(ctx, r, camName)
	c.publishValues(camName, camcmd.ParamValues(params))
	published := make(map[string]bool, len(paramTopics))
	for id, v := range params {
		pt, ok := paramTopics[id]
		// Param 50 is the far LEDs only on a camera with an IR range.
		if !ok || (hasRange && pt.topic == "irled") {
			continue
		}
		n, ok := paramInt(v)
		if !ok {
			continue
		}
		if payload, ok := pt.format(n); ok {
			c.publish(fmt.Sprintf("%s/%s/%s", c.topic, camName, pt.topic), payload, true)
			published[pt.topic] = true
		}
	}
	if published["bitrate"] && published["res"] {
		return nil
	}
	vp, err := r.GetVideoParam(ctx, camName)
	if err != nil {
		c.log.Debug().Err(err).Str("cam", camName).Msg("K10050 video param read failed")
		return nil
	}
	for topic, n := range map[string]int{"bitrate": vp.Bitrate, "res": vp.Res, "fps": vp.FPS} {
		if published[topic] {
			continue
		}
		if payload, ok := numberParam(n); ok {
			c.publish(fmt.Sprintf("%s/%s/%s", c.topic, camName, topic), payload, true)
		}
	}
	return nil
}

// readIRRange publishes ir_range and irled for a camera that reports far
// and near IR LEDs, and the Home Assistant select at the first report. It
// returns false for any other camera.
func (c *Client) readIRRange(ctx context.Context, r paramReader, camName string) bool {
	v, err := r.GetIRRange(ctx, camName)
	if err != nil {
		if !errors.Is(err, wyzectl.ErrNoIRRange) {
			c.log.Debug().Err(err).Str("cam", camName).Msg("K10620 IR LED read failed")
		}
		_, known := c.irRange.Load(camName)
		return known
	}
	if _, known := c.irRange.LoadOrStore(camName, true); !known {
		if cam := c.camMgr.GetCamera(camName); cam != nil {
			c.PublishDiscovery(cam)
		}
	}
	c.publish(fmt.Sprintf("%s/%s/ir_range", c.topic, camName), string(v), true)
	c.publish(fmt.Sprintf("%s/%s/irled", c.topic, camName), onOffWord(v != wyzectl.IRRangeOff), true)
	return true
}

// readNightTrigger publishes night_trigger for a camera that reports it,
// and the Home Assistant select at the first report.
func (c *Client) readNightTrigger(ctx context.Context, r paramReader, camName string) {
	v, err := r.GetNightTrigger(ctx, camName)
	if err != nil {
		if !errors.Is(err, wyzectl.ErrNoNightTrigger) {
			c.log.Debug().Err(err).Str("cam", camName).Msg("K10624 night vision trigger read failed")
		}
		return
	}
	if _, known := c.nightTrigger.LoadOrStore(camName, true); !known {
		if cam := c.camMgr.GetCamera(camName); cam != nil {
			c.PublishDiscovery(cam)
		}
	}
	c.publish(fmt.Sprintf("%s/%s/night_trigger", c.topic, camName), string(v), true)
}

// readCard publishes the microSD card that the camera reported at the login
// of its session.
func (c *Client) readCard(ctx context.Context, r paramReader, camName string) {
	cam := c.camMgr.GetCamera(camName)
	if cam == nil {
		return
	}
	card, err := r.GetCard(ctx, camName)
	if err != nil {
		if !errors.Is(err, wyzectl.ErrNoCard) {
			c.log.Debug().Err(err).Str("cam", camName).Msg("microSD card read failed")
		}
		return
	}
	if !cam.SetSessionCard(card) {
		return
	}
	c.publishCard(cam)
	if card.State() == "ready" && card.Capacity > 0 {
		c.publish(fmt.Sprintf("%s/%s/sd_card_total", c.topic, camName), strconv.Itoa(card.Capacity), true)
	}
}

// publishCard publishes the state and the used space of the card of cam, and
// the Home Assistant sensor at the first report of each.
func (c *Client) publishCard(cam *camera.Camera) {
	info := cam.GetInfo()
	if info.SDCard == "" {
		return
	}
	_, known := c.card.LoadOrStore(cam.Name(), true)
	if info.SDCardUsed != nil {
		_, space := c.cardUsed.LoadOrStore(cam.Name(), true)
		known = known && space
	}
	if fixed, _ := info.ReportsCard(); !known && !fixed {
		c.PublishDiscovery(cam)
	}
	c.publish(fmt.Sprintf("%s/%s/sd_card", c.topic, cam.Name()), info.SDCard, true)
	if info.SDCardUsed != nil {
		c.publish(fmt.Sprintf("%s/%s/sd_card_used", c.topic, cam.Name()), strconv.Itoa(*info.SDCardUsed), true)
	}
}

// rereadIR reads the settings again after an IR command: irled and
// ir_range switch the same LEDs.
func (c *Client) rereadIR(camName, property string) {
	if property != "irled" && property != "ir_range" {
		return
	}
	if cam := c.camMgr.GetCamera(camName); c.reader != nil && cam != nil && cam.UsesTUTK() {
		c.pollParams(camName)
	}
}

// RunParamPoller reads the settings of each TUTK camera with a live
// session every interval, with no wake, so it never keeps a camera
// awake. Blocks until ctx ends.
func (c *Client) RunParamPoller(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = paramPollInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !c.IsConnected() || c.reader == nil {
			continue
		}
		for _, cam := range c.camMgr.Cameras() {
			if cam.UsesTUTK() && cam.GetState() == camera.StateStreaming {
				c.pollParams(cam.Name())
			}
		}
	}
}

// pollParams queues one quiet read for camName, unless one is waiting.
func (c *Client) pollParams(camName string) {
	if _, busy := c.polling.LoadOrStore(camName, true); busy {
		return
	}
	c.runOrdered(camName, func() {
		defer c.polling.Delete(camName)
		err := c.readParams(c.ctx(), c.reader, camName)
		if err != nil && !errors.Is(err, wyzectl.ErrCameraOffline) {
			c.log.Debug().Err(err).Str("cam", camName).Msg("camera settings read failed")
		}
	})
}

// handleGetCommand handles <topic>/<cam>/<property>/get. state and
// power republish the bridge's own values. A camera setting reads all
// settings from the camera, and wakes it if no viewer holds a session.
func (c *Client) handleGetCommand(camName, property string) {
	cam := c.camMgr.GetCamera(camName)
	if cam == nil {
		c.log.Warn().Str("cam", camName).Msg("unknown camera in MQTT get command")
		return
	}
	switch property {
	case "state", "power":
		c.PublishCameraState(cam)
		return
	case "camera_info":
		c.PublishCameraInfo(cam)
		return
	case "update_snapshot":
		if c.onSnapshot != nil {
			ctx := c.ctx()
			safe.Go(safe.Name{"snapshot", camName}, func() { c.onSnapshot(ctx, camName) })
		}
		return
	}
	if property == "cruise_points" {
		if c.ctl == nil || !cam.UsesTUTK() || !cam.GetInfo().IsPanCam() {
			c.log.Warn().Str("cam", camName).Msg("cruise_points readback needs a TUTK pan camera and go2rtc")
			return
		}
		c.runOrdered(camName, func() {
			points, err := c.ctl.GetCruisePoints(c.ctx(), camName)
			if err != nil {
				c.logControlErr(camName, "cruise_points", err)
				return
			}
			c.publishCruisePoints(camName, points)
		})
		return
	}
	info := cam.GetInfo()
	if r, ok := c.gwell.(gwellReader); ok && !cam.UsesTUTK() && (property == "param_info" && info.GwellLenses() > 0 || info.HasGwellSetting(property)) {
		safe.Go(safe.Name{"gwell settings", camName}, func() { c.readGwell(r, camName, info) })
		return
	}
	if !readable(property) {
		c.log.Debug().Str("cam", camName).Str("property", property).Msg("MQTT get for a property with no readback")
		return
	}
	if c.wokenReader == nil || !cam.UsesTUTK() {
		c.log.Warn().Str("cam", camName).Str("property", property).Msg("camera settings readback needs a TUTK camera and go2rtc")
		return
	}
	c.runOrdered(camName, func() {
		if err := c.readParams(c.ctx(), c.wokenReader, camName); err != nil {
			c.logControlErr(camName, "param_info", err)
		}
	})
}

// readable says whether property comes back from readParams.
func readable(property string) bool {
	switch property {
	case "param_info", "ir_range", "night_trigger", "spotlight", "spotlight_brightness", "siren_light",
		"time_watermark", "logo_watermark", "record_sound", "sound_detection", "motion_sensitivity", "sound_sensitivity":
		return true
	}
	for _, pt := range paramTopics {
		if pt.topic == property {
			return true
		}
	}
	return false
}

func (c *Client) ctx() context.Context {
	if c.rootCtx == nil {
		return context.Background()
	}
	return c.rootCtx
}
