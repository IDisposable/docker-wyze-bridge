package webui

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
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

// settingsReader reads the cloud settings of a camera. *wyzeapi.Client
// has it.
type settingsReader interface {
	GetDeviceSettings(cam wyzeapi.CameraInfo) (map[string]string, error)
}

// cloudSettings is the reader for a camera with its settings in the Wyze
// cloud, else nil.
func (s *Server) cloudSettings(info wyzeapi.CameraInfo) settingsReader {
	r, ok := s.cloud.(settingsReader)
	if !ok || !info.HasCloudSettings() {
		return nil
	}
	return r
}

// allowSlowReply takes the server's write timeout off the reply for a camera
// with Gwell settings: a request can wait longer than that for a session. The
// gwell-proxy client has its own timeout.
func allowSlowReply(w http.ResponseWriter, info wyzeapi.CameraInfo) {
	if info.GwellLenses() > 0 {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	}
}

// gwellReader reads the settings of a camera through gwell-proxy.
// *gwellctl.Client has it.
type gwellReader interface {
	Settings(ctx context.Context, mac string) (map[string]int, error)
}

// gwellSettings is the reader for a camera with Gwell settings, else nil.
func (s *Server) gwellSettings(info wyzeapi.CameraInfo) gwellReader {
	r, ok := s.gwell.(gwellReader)
	if !ok || info.GwellLenses() == 0 {
		return nil
	}
	return r
}

// alertReader reads the notifications and motion detection switches from the
// Wyze cloud. *wyzeapi.Client has it.
type alertReader interface {
	GetAlertSwitches(cam wyzeapi.CameraInfo) (map[string]string, error)
}

// readAlerts starts a read of the alert switches. The returned function adds
// them to settings; what the camera itself reported wins.
func (s *Server) readAlerts(cam *camera.Camera) func(settings map[string]string) {
	r, ok := s.cloud.(alertReader)
	if !ok {
		return func(map[string]string) {}
	}
	info := cam.GetInfo()
	got := make(chan map[string]string, 1)
	safe.Go(safe.Name{"alert switches", cam.Name()}, func() {
		alerts, err := r.GetAlertSwitches(info)
		if err != nil {
			s.log.Debug().Err(err).Str("cam", info.Name).Msg("alert switches read failed")
		}
		got <- alerts
	}, func() { got <- nil })
	return func(settings map[string]string) {
		select {
		case alerts := <-got:
			for name, v := range alerts {
				if _, ok := settings[name]; !ok {
					settings[name] = v
				}
			}
		case <-time.After(alertsTimeout):
		}
	}
}

// writeSettings replies with settings that are not from a TUTK session, and
// gives them to the observer. The TUTK ones have a poller of their own.
func (s *Server) writeSettings(w http.ResponseWriter, cam string, settings map[string]string) {
	if s.onSettingsRead != nil {
		mirror := maps.Clone(settings)
		safe.Go(safe.Name{"settings read", cam}, func() { s.onSettingsRead(cam, mirror) })
	}
	writeJSON(w, map[string]any{"status": "ok", "camera": cam, "settings": settings})
}

// handleSettings serves GET /api/cameras/{name}/settings: the camera's
// settings, read over the live TUTK session with no wake. For a camera
// with a light stream it opens a commands-only session, for a camera with
// Gwell settings it asks gwell-proxy, and for a devicemgmt camera it reads
// the settings from the Wyze cloud. The alert switches come from the cloud.
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request, cam *camera.Camera) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	light := ""
	if s.camMgr != nil {
		light = s.camMgr.LightStream(cam.Name())
	}
	if info := cam.GetInfo(); !cam.UsesTUTK() && light == "" && s.gwellSettings(info) != nil {
		allowSlowReply(w, info)
		addAlerts := s.readAlerts(cam)
		read, err := s.gwellSettings(info).Settings(r.Context(), info.MAC)
		if err != nil {
			// 503 stops the page: gwell-proxy did its own retry.
			writeJSONError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		settings := camcmd.GwellValues(info, read)
		if r := s.cloudSettings(info); r != nil {
			if more, err := r.GetDeviceSettings(info); err != nil {
				s.log.Debug().Err(err).Str("cam", cam.Name()).Msg("cloud settings read failed")
			} else {
				maps.Copy(settings, more)
			}
		}
		addAlerts(settings)
		s.writeSettings(w, cam.Name(), settings)
		return
	}
	if !cam.UsesTUTK() && light == "" {
		r := s.cloudSettings(cam.GetInfo())
		if r == nil {
			writeJSONError(w, http.StatusNotImplemented, "settings readback is not available for this camera")
			return
		}
		addAlerts := s.readAlerts(cam)
		settings, err := r.GetDeviceSettings(cam.GetInfo())
		if err != nil {
			// 503 stops the page: a 502 is tried again, and each try is a
			// request to Wyze.
			writeJSONError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		addAlerts(settings)
		s.writeSettings(w, cam.Name(), settings)
		return
	}
	ctl := s.ptz.Load()
	if ctl == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "bridge still starting; go2rtc not yet ready")
		return
	}
	name, timeout := cam.Name(), settingsReadTimeout
	if light != "" {
		// No viewer holds a session of this stream: go2rtc dials it.
		ctl, name, timeout = ctl.ControlWoken(), light, settingsWakeTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	params, err := ctl.GetParams(ctx, name)
	if err != nil {
		writePTZError(w, err)
		return
	}
	settings := camcmd.ParamValues(params)
	for id, sp := range settingParams {
		n, ok := params[id].(float64)
		if !ok || n != float64(int(n)) {
			continue
		}
		if v, ok := sp.format(int(n)); ok {
			settings[sp.property] = v
		}
	}
	if v, err := ctl.GetIRRange(ctx, name); err == nil {
		// Param 50 is the far LEDs only on this camera.
		settings["ir_range"], settings["irled"] = string(v), "on"
		if v == wyzectl.IRRangeOff {
			settings["irled"] = "off"
		}
	}
	if v, err := ctl.GetNightTrigger(ctx, name); err == nil {
		settings["night_trigger"] = string(v)
	}
	if info, err := ctl.GetLight(ctx, name); err == nil {
		maps.Copy(settings, camcmd.LightValues(cam.GetInfo().Model, info))
	}
	s.readAlerts(cam)(settings)
	writeJSON(w, map[string]any{"status": "ok", "camera": cam.Name(), "settings": settings})
}

const (
	settingsReadTimeout = 10 * time.Second
	settingsWakeTimeout = 45 * time.Second
	alertsTimeout       = 5 * time.Second
)
