package webui

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// setCameraProperty sends a camera setting through camcmd. It returns
// the value to publish as soon as one path applies it; the cloud send
// goes on after the reply.
func (s *Server) setCameraProperty(cam *camera.Camera, property, raw string) (string, error) {
	sender := &camcmd.Sender{Log: s.log}
	if ctl := s.ptz.Load(); ctl != nil {
		sender.Local = ctl
		sender.Wake = ctl.Woken()
		sender.Light = ctl.ControlWoken()
	}
	if s.cloud != nil {
		sender.Cloud = s.cloud
	}
	sender.Gwell = s.gwell
	sender.Lake = s.lakeRemote
	info := cam.GetInfo()
	target := camcmd.Target{Name: cam.Name(), Info: info, TUTK: cam.UsesTUTK()}
	if s.camMgr != nil {
		target.LightStream = s.camMgr.LightStream(cam.Name())
	}

	ctx := s.rootCtx
	if ctx == nil {
		ctx = context.Background()
	}
	applied := make(chan string, 1)
	failed := make(chan error, 1)
	safe.Go(safe.Name{"setting", property}, func() {
		err := sender.Set(ctx, target, property, raw, func(publish string) { applied <- publish })
		if err != nil {
			failed <- err
		}
	}, func() { failed <- errSettingPanic })
	select {
	case v := <-applied:
		return v, nil
	case err := <-failed:
		return "", err
	case <-ctx.Done():
		return "", errors.New("bridge is shutting down")
	}
}

// recordCommand adds a camera command to the event log and the debug log.
func (s *Server) recordCommand(cam, msg string) {
	s.log.Debug().Str("cam", cam).Str("command", msg).Msg("command from the WebUI or the API")
	if evLog := s.Events(); evLog != nil {
		evLog.Record(Event{Kind: "command", Camera: cam, Message: msg})
	}
}

// mirrorProperty sends a value set from the WebUI to the MQTT state
// topic, so Home Assistant shows it.
func (s *Server) mirrorProperty(cam, topic, value string) {
	if s.onPropertySet == nil {
		return
	}
	safe.Go(safe.Name{"property set", cam}, func() { s.onPropertySet(cam, topic, value) })
}

// settingParams maps the K10020 param ids to the detail page's
// properties and turns each value into the button value it matches.
var settingParams = map[string]struct {
	property string
	format   func(n int) (string, bool)
}{
	"2": {"night_vision", func(n int) (string, bool) {
		if n < 1 || n > 3 {
			return "", false
		}
		return wyzectl.NightVisionMode(n).String(), true
	}},
	"1":  {"status_light", switchSetting},
	"3":  {"bitrate", numberSetting},
	"5":  {"fps", numberSetting},
	"6":  {"hor_flip", flipSetting},
	"7":  {"ver_flip", flipSetting},
	"13": {"motion_detection", switchSetting},
	"21": {"motion_tagging", switchSetting},
	"50": {"irled", switchSetting},
}

// switchSetting reads a K10020 switch: 1 is on and 2 is off.
func switchSetting(n int) (string, bool) {
	switch n {
	case 1:
		return "on", true
	case 2:
		return "off", true
	}
	return "", false
}

func numberSetting(n int) (string, bool) {
	if n < 1 {
		return "", false
	}
	return strconv.Itoa(n), true
}

func flipSetting(n int) (string, bool) {
	switch n {
	case 1:
		return "off", true
	case 2:
		return "on", true
	}
	return "", false
}

// handleSettings serves GET /api/cameras/{name}/settings: the camera's
// TUTK settings (flip, night vision, status light, IR LED, motion,
// bitrate, fps), read over the live TUTK session with no wake.
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request, cam *camera.Camera) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	if !cam.UsesTUTK() {
		writeJSONError(w, http.StatusNotImplemented, "settings readback is only available for TUTK cameras")
		return
	}
	ctl := s.ptz.Load()
	if ctl == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "bridge still starting; go2rtc not yet ready")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), settingsReadTimeout)
	defer cancel()
	params, err := ctl.GetParams(ctx, cam.Name())
	if err != nil {
		writePTZError(w, err)
		return
	}
	settings := map[string]string{}
	for id, sp := range settingParams {
		n, ok := params[id].(float64)
		if !ok || n != float64(int(n)) {
			continue
		}
		if v, ok := sp.format(int(n)); ok {
			settings[sp.property] = v
		}
	}
	if v, err := ctl.GetIRRange(ctx, cam.Name()); err == nil {
		// Param 50 is the far LEDs only on this camera.
		settings["ir_range"], settings["irled"] = string(v), "on"
		if v == wyzectl.IRRangeOff {
			settings["irled"] = "off"
		}
	}
	if v, err := ctl.GetNightTrigger(ctx, cam.Name()); err == nil {
		settings["night_trigger"] = string(v)
	}
	writeJSON(w, map[string]any{"status": "ok", "camera": cam.Name(), "settings": settings})
}

const settingsReadTimeout = 10 * time.Second
