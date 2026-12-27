package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// handleFavicon serves the embedded icon.png as the tab favicon.
// Browsers accept PNG as favicon even when they request /favicon.ico.
func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	data, err := staticFS.ReadFile("static/icon.png")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(data)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	uptime := int(time.Since(s.startTime).Seconds())
	body := map[string]any{
		"status":  "ok",
		"version": s.version,
		"uptime":  uptime,
	}
	// Surfaces the active issue count so HA can drive a binary
	// sensor (config OK / problems) off /api/health.
	body["config_errors"] = s.issues.Count()
	if issueList := s.issues.List(); len(issueList) > 0 {
		body["issues"] = issueList
		body["status"] = "degraded"
	}
	writeJSON(w, body)
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	body := map[string]any{"version": s.version}
	if api := s.go2rtc(); api != nil {
		if info, err := api.GetInfo(r.Context()); err == nil {
			body["go2rtc_version"] = info.Version
			if info.Revision != "" {
				body["go2rtc_revision"] = info.Revision
			}
		}
	}
	writeJSON(w, body)
}

func (s *Server) handleAPICameras(w http.ResponseWriter, r *http.Request) {
	cameras := s.camMgr.Cameras()
	result := make([]map[string]any, 0, len(cameras))
	for _, cam := range cameras {
		result = append(result, s.cameraJSON(cam))
	}
	writeJSON(w, result)
}

// cameraJSON is the camera's StatusJSON, plus the lenses that have a stream
// of their own.
func (s *Server) cameraJSON(cam *camera.Camera) map[string]any {
	status := cam.StatusJSON()
	if lenses := s.camMgr.Lenses(cam); len(lenses) > 0 {
		list := make([]map[string]any, len(lenses))
		for i, l := range lenses {
			list[i] = map[string]any{"lens": l.Number, "stream": l.Stream, "nickname": l.Nickname}
		}
		status["lenses"] = list
	}
	return status
}

// handleAPIDiscover triggers a bridge-wide Wyze API rediscovery on
// demand (POST-only to keep it out of accidental prefetch/preview).
// The actual work runs asynchronously — we acknowledge and let
// runDiscover write its completion Event to the metrics log.
func (s *Server) handleAPIDiscover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if s.onDiscoverReq == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "discover hook not wired")
		return
	}
	safe.Go("discover", func() { s.onDiscoverReq(s.rootCtx) })
	writeJSON(w, map[string]string{"status": "ok"})
}

func (s *Server) handleAPICameraAction(w http.ResponseWriter, r *http.Request) {
	// Parse: /api/cameras/{name} or /api/cameras/{name}/{action}
	path := strings.TrimPrefix(r.URL.Path, "/api/cameras/")
	parts := strings.SplitN(path, "/", 2)
	name := parts[0]

	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "camera name required")
		return
	}

	cam := s.camMgr.GetCamera(name)
	if cam == nil {
		writeJSONError(w, http.StatusNotFound, "camera not found")
		return
	}

	if len(parts) == 1 || parts[1] == "" {
		// GET /api/cameras/{name}
		writeJSON(w, s.cameraJSON(cam))
		return
	}

	action := parts[1]
	// reqCtx: synchronous handlers; cancelled on client disconnect.
	// s.rootCtx: spawned supervisors; cancelled on bridge shutdown.
	reqCtx := r.Context()

	switch {
	case action == "restart" && r.Method == "POST":
		// rootCtx: a page that closes must not stop the reconnect halfway.
		s.camMgr.RestartStream(s.rootCtx, name)
		writeJSON(w, map[string]string{"status": "ok"})

	case action == "quality" && r.Method == "POST":
		var body struct {
			Quality string `json:"quality"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		// "" goes back to the default (QUALITY_<CAM> / QUALITY). The
		// choice is saved by MAC; see camera/quality.go.
		effective, err := s.camMgr.SetQuality(reqCtx, name, body.Quality)
		switch {
		case errors.Is(err, camera.ErrBadQuality), errors.Is(err, camera.ErrQualityNotTUTK):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]string{"status": "ok", "quality": effective, "saved": strings.ToLower(strings.TrimSpace(body.Quality))})

	case action == "audio" && r.Method == "POST":
		var body struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		if err := s.camMgr.SetAudio(s.rootCtx, name, body.Enabled); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]any{"status": "ok", "audio": body.Enabled, "settings": s.audioMarks(cam)})

	case action == "stream" && r.Method == "POST":
		// Start or stop the go2rtc stream: body {"action":"start"|"stop"},
		// the same as MQTT state/set.
		var body struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		switch body.Action {
		case "start":
			safe.Go(safe.Name{"start", name}, func() { s.camMgr.StartStream(s.rootCtx, name) })
		case "stop":
			safe.Go(safe.Name{"stop", name}, func() { s.camMgr.StopStream(s.rootCtx, name) })
		default:
			writeJSONError(w, http.StatusBadRequest, "action must be start or stop")
			return
		}
		s.recordCommand(name, "stream "+body.Action)
		writeJSON(w, map[string]string{"status": "ok", "camera": name, "action": body.Action})

	case action == "power" && r.Method == "POST":
		// Wyze cloud power: body {"state":"on"|"off"}, the same as MQTT
		// power/set. The stream starts or stops with it.
		var body struct {
			State string `json:"state"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		if body.State != "on" && body.State != "off" {
			writeJSONError(w, http.StatusBadRequest, "state must be on or off")
			return
		}
		if s.cloud == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "Wyze API not wired")
			return
		}
		if err := s.cloud.RunAction(cam.GetInfo(), "power_"+body.State); err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		cam.SetPower(body.State)
		s.mirrorProperty(name, "power", body.State)
		s.recordCommand(name, "power "+body.State)
		if body.State == "on" {
			safe.Go(safe.Name{"start", name}, func() { s.camMgr.StartStream(s.rootCtx, name) })
		} else {
			safe.Go(safe.Name{"stop", name}, func() { s.camMgr.PowerOffStream(s.rootCtx, name) })
		}
		writeJSON(w, map[string]string{"status": "ok", "camera": name, "power": body.State})

	case action == "photo" && r.Method == "POST":
		// Photo to the camera's microSD card over its TUTK session, the
		// same as MQTT set/take_photo.
		if !cam.UsesTUTK() {
			writeJSONError(w, http.StatusNotImplemented, "take photo is only available for TUTK cameras")
			return
		}
		ctl := s.ptz.Load()
		if ctl == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "bridge still starting; go2rtc not yet ready")
			return
		}
		if err := ctl.TakePhoto(reqCtx, name); err != nil {
			writePTZError(w, err)
			return
		}
		s.recordCommand(name, "take photo")
		writeJSON(w, map[string]string{"status": "ok", "camera": name})

	case action == "snapshot" && r.Method == "POST":
		if s.onSnapReq == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "snapshot manager not wired")
			return
		}
		// Fire-and-forget: capture outlives the HTTP response.
		safe.Go(safe.Name{"snapshot", name}, func() { s.onSnapReq(s.rootCtx, name) })
		writeJSON(w, map[string]string{"status": "ok", "camera": name})

	case action == "record" && r.Method == "POST":
		if s.recMgr == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "recording manager not wired")
			return
		}
		var body struct {
			Action string `json:"action"` // "start" | "stop"
		}
		_ = json.NewDecoder(r.Body).Decode(&body) // body optional; "start" default
		controller, ok := s.recMgr.(recordingController)
		if !ok {
			writeJSONError(w, http.StatusNotImplemented, "recording manager does not support start/stop")
			return
		}
		switch body.Action {
		case "stop":
			controller.Stop(name)
		default:
			// rootCtx: the recorder supervisor outlives this request.
			if err := controller.Start(s.rootCtx, name); err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		writeJSON(w, map[string]any{
			"status":    "ok",
			"camera":    name,
			"recording": s.recMgr.IsRecording(name),
		})

	case action == "ptz":
		s.handlePTZ(w, r, cam)

	case action == "speak":
		s.handleSpeak(w, r, cam)
	case action == "settings":
		s.handleSettings(w, r, cam)
	case action == "option" && r.Method == "POST":
		s.handleOption(w, r, cam)
	case action == "property" && r.Method == "POST":
		// Camera-side setting: body {"property":"hor_flip","value":"on"}.
		// camcmd sends it locally first, then to the cloud; the reply
		// comes when the first path applies it.
		var body struct {
			Property string `json:"property"`
			Value    string `json:"value"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		// MQTT names the siren "alarm" in its set and state topics.
		topic := body.Property
		switch body.Property {
		case "alarm":
			body.Property = "siren"
		case "siren":
			topic = "alarm"
		}
		if body.Property == "siren" && (s.cfg == nil || !s.cfg.SirenEnabled) {
			writeJSONError(w, http.StatusForbidden, "siren is off; set SIREN_ENABLED=true to allow it")
			return
		}
		if !camcmd.Known(body.Property) {
			writeJSONError(w, http.StatusBadRequest, "unknown property")
			return
		}
		if _, ok := camcmd.Parse(body.Property, body.Value); !ok {
			writeJSONError(w, http.StatusBadRequest, "invalid value for "+body.Property)
			return
		}
		allowSlowReply(w, cam.GetInfo())
		published, err := s.setCameraProperty(cam, body.Property, body.Value)
		if err != nil {
			status := http.StatusBadGateway
			if errors.Is(err, camcmd.ErrNoRoute) || errors.Is(err, camcmd.ErrGarageDongle) {
				status = http.StatusServiceUnavailable
			}
			writeJSONError(w, status, err.Error())
			return
		}
		s.recordCommand(name, body.Property+" = "+body.Value)
		s.mirrorProperty(name, topic, published)
		writeJSON(w, map[string]any{"status": "ok", "property": body.Property, "value": published})

	case action == "reboot" && r.Method == "POST":
		// Reboot the camera itself through the Wyze cloud (the "restart"
		// run_action), then re-register the stream so go2rtc dials the
		// camera fresh when it's back. Distinct from "restart", which
		// only re-registers the stream.
		if s.cloud == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "Wyze API not wired")
			return
		}
		err := s.cloud.RunAction(cam.GetInfo(), "restart")
		if errors.Is(err, wyzeapi.ErrNotSupported) {
			writeJSONError(w, http.StatusNotImplemented, "the Wyze cloud has no reboot for this camera")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		if evLog := s.Events(); evLog != nil {
			evLog.Record(Event{Kind: "command", Camera: name, Message: "reboot requested"})
		}
		// rootCtx: the reconnect outlives this request.
		safe.Go(safe.Name{"restart", name}, func() { s.camMgr.RestartStream(s.rootCtx, name) })
		writeJSON(w, map[string]string{"status": "ok"})

	case action == "pin" && r.Method == "POST":
		// Pin the camera's LAN address: body {"ip":"192.168.4.151"};
		// an empty ip unpins. Persisted by MAC; see camera.PinLanIP.
		var body struct {
			IP string `json:"ip"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		effective, err := s.camMgr.PinLanIP(s.rootCtx, name, body.IP)
		switch {
		case errors.Is(err, camera.ErrBadPinIP), errors.Is(err, camera.ErrNotLANCamera):
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		case err != nil:
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if evLog := s.Events(); evLog != nil {
			msg := "address pinned to " + body.IP
			if strings.TrimSpace(body.IP) == "" {
				msg = "address unpinned (now " + effective + ")"
			}
			evLog.Record(Event{Kind: "lan_ip", Camera: name, Message: msg})
		}
		writeJSON(w, map[string]any{"status": "ok", "ip": effective, "pinned_ip": cam.PinnedIP()})

	case action == "ignore" && r.Method == "POST":
		// Drops the camera from the registry for good (persisted by
		// MAC); /api/ignored/<mac>/restore brings it back.
		entry, err := s.camMgr.Ignore(reqCtx, name)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if evLog := s.Events(); evLog != nil {
			evLog.Record(Event{Kind: "ignore", Camera: name, Message: "ignored (" + entry.MAC + ")"})
		}
		writeJSON(w, map[string]any{"status": "ok", "ignored": entry})

	default:
		writeJSONError(w, http.StatusNotFound, "not found")
	}
}

// handlePTZ drives a pan/tilt camera. A TUTK camera goes through go2rtc's
// Wyze control endpoints; the others through handleLivePTZ. GET returns the
// current position; POST accepts one of:
//
//	{"action":"move","direction":"left|right|up|down|stop","speed":1-9}
//	{"action":"step","direction":"left|right|up|down","degrees":1-90}
//	{"action":"goto","vertical":0-180,"horizontal":0-359}
//	{"action":"home"}
//	{"action":"cruise","on":true}
//	{"action":"tracking","on":false}
//	{"action":"point","point":1-4}
//
// "move" starts the motor; it keeps going until "stop" or a travel
// limit, so press-and-hold UIs send move on press and stop on release.
// "step" reads the current position and moves a fixed number of
// degrees (default 15). It is latency-proof, so it suits taps over
// slow links where a stop could arrive late and overshoot.
func (s *Server) handlePTZ(w http.ResponseWriter, r *http.Request, cam *camera.Camera) {
	info := cam.GetInfo()
	if !info.IsPanCam() {
		writeJSONError(w, http.StatusBadRequest, "camera does not support pan/tilt")
		return
	}
	if info.IsLakeStreamer() {
		s.handleLivePTZ(w, r, cam, s.lakeRemote, cam.Name())
		return
	}
	if m, ok := s.gwell.(liveMover); ok && cam.UsesGwell() {
		s.handleLivePTZ(w, r, cam, m, info.MAC)
		return
	}
	if !cam.UsesTUTK() {
		writeJSONError(w, http.StatusNotImplemented, "pan/tilt is not available over the camera's stream protocol")
		return
	}
	ctl := s.ptz.Load()
	if ctl == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "bridge still starting; go2rtc not yet ready")
		return
	}
	name := cam.Name()
	ctx := r.Context()

	if r.Method == http.MethodGet {
		pos, err := ctl.GetPTZPosition(ctx, name)
		if err != nil {
			writePTZError(w, err)
			return
		}
		writeJSON(w, map[string]any{"status": "ok", "camera": name, "position": pos})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeJSONError(w, http.StatusMethodNotAllowed, "GET or POST required")
		return
	}

	var body struct {
		Action     string `json:"action"`
		Direction  string `json:"direction"`
		Speed      *int   `json:"speed"`
		Vertical   *int   `json:"vertical"`
		Horizontal *int   `json:"horizontal"`
		Degrees    *int   `json:"degrees"`
		On         *bool  `json:"on"`
		Point      *int   `json:"point"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}

	var err error
	switch body.Action {
	case "move", "":
		dir, ok := wyzectl.ParseRotationDirection(body.Direction)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "direction must be left, right, up, down or stop")
			return
		}
		speed := 5
		if body.Speed != nil {
			speed = *body.Speed
		}
		if speed < 1 || speed > 9 {
			writeJSONError(w, http.StatusBadRequest, "speed must be 1-9")
			return
		}
		err = ctl.RotateByAction(ctx, name, dir, uint8(speed))
	case "goto":
		if body.Vertical == nil || body.Horizontal == nil {
			writeJSONError(w, http.StatusBadRequest, "goto requires vertical and horizontal")
			return
		}
		v, h := *body.Vertical, *body.Horizontal
		if v < 0 || v > 180 || h < 0 || h > 359 {
			writeJSONError(w, http.StatusBadRequest, "vertical must be 0-180 and horizontal 0-359")
			return
		}
		err = ctl.SetPTZPosition(ctx, name, uint8(v), uint16(h))
	case "step":
		dir, ok := wyzectl.ParseRotationDirection(body.Direction)
		if !ok || dir == wyzectl.RotationStop {
			writeJSONError(w, http.StatusBadRequest, "direction must be left, right, up or down")
			return
		}
		deg := 15
		if body.Degrees != nil {
			deg = *body.Degrees
		}
		if deg < 1 || deg > 90 {
			writeJSONError(w, http.StatusBadRequest, "degrees must be 1-90")
			return
		}
		pos, perr := ctl.GetPTZPosition(ctx, name)
		if perr != nil {
			writePTZError(w, perr)
			return
		}
		v, h := stepPosition(pos, ctl.PTZSwap(ctx, name).Direction(dir), deg)
		err = ctl.SetPTZPosition(ctx, name, v, h)
	case "home":
		err = ctl.ResetRotation(ctx, name)
	case "cruise", "tracking":
		if body.On == nil {
			writeJSONError(w, http.StatusBadRequest, body.Action+" requires on")
			return
		}
		err = s.setPanSwitch(cam, body.Action, *body.On)
	case "point":
		// Go to a cruise point stored in the Wyze app (1-4).
		if body.Point == nil || *body.Point < 1 {
			writeJSONError(w, http.StatusBadRequest, "point must be 1 or more")
			return
		}
		points, perr := ctl.GetCruisePoints(ctx, name)
		if perr != nil {
			writePTZError(w, perr)
			return
		}
		n := *body.Point
		if n > len(points) {
			writeJSONError(w, http.StatusNotFound, fmt.Sprintf("cruise point %d is not stored on the camera (%d stored)", n, len(points)))
			return
		}
		p := points[n-1]
		err = ctl.SetPTZPosition(ctx, name, p.Vertical, p.Horizontal)
		if err == nil {
			s.mirrorProperty(name, "cruise_point", strconv.Itoa(n))
		}
	default:
		writeJSONError(w, http.StatusBadRequest, "action must be move, step, goto, home, cruise, tracking or point")
		return
	}
	if err != nil {
		writePTZError(w, err)
		return
	}
	if body.Action != "move" && body.Action != "" && body.Action != "step" {
		s.recordCommand(name, "ptz "+body.Action)
	}
	writeJSON(w, map[string]string{"status": "ok", "camera": name})
}

// setPanSwitch does the cruise and tracking actions.
func (s *Server) setPanSwitch(cam *camera.Camera, action string, on bool) error {
	property, state := "pan_cruise", "off"
	if action == "tracking" {
		property = "motion_tracking"
	}
	if on {
		state = "on"
	}
	published, err := s.setCameraProperty(cam, property, state)
	if err == nil {
		s.mirrorProperty(cam.Name(), property, published)
	}
	return err
}

// liveMover turns a camera through its live session. id is the camera name
// for Lake and the MAC for Gwell.
type liveMover interface {
	RotateByAction(ctx context.Context, id string, dir wyzectl.RotationDirection, speed uint8) error
	Step(ctx context.Context, id string, dir wyzectl.RotationDirection, deg int) error
	GoToPoint(ctx context.Context, id string, info wyzeapi.CameraInfo, n int) error
	Home(ctx context.Context, id string, info wyzeapi.CameraInfo) error
}

// handleLivePTZ is handlePTZ for a Lake or a Gwell camera, which turns
// through its live session: move, step, point (a waypoint of the Wyze app) and
// home. Cruise and tracking go through camcmd. The camera does not report its position, so a step is a short turn of
// about the degrees asked for.
func (s *Server) handleLivePTZ(w http.ResponseWriter, r *http.Request, cam *camera.Camera, m liveMover, id string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required; this camera does not report its position")
		return
	}
	var body struct {
		Action    string `json:"action"`
		Direction string `json:"direction"`
		Degrees   *int   `json:"degrees"`
		Point     int    `json:"point"`
		On        *bool  `json:"on"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	name, ctx := cam.Name(), r.Context()
	dir, dirOK := wyzectl.ParseRotationDirection(body.Direction)

	var err error
	switch body.Action {
	case "move", "":
		if !dirOK {
			writeJSONError(w, http.StatusBadRequest, "direction must be left, right, up, down or stop")
			return
		}
		err = m.RotateByAction(ctx, id, dir, 0)
	case "step":
		if !dirOK || dir == wyzectl.RotationStop {
			writeJSONError(w, http.StatusBadRequest, "direction must be left, right, up or down")
			return
		}
		deg := 15
		if body.Degrees != nil {
			deg = *body.Degrees
		}
		if deg < 1 || deg > 90 {
			writeJSONError(w, http.StatusBadRequest, "degrees must be 1-90")
			return
		}
		err = m.Step(ctx, id, dir, deg)
	case "point":
		if err = m.GoToPoint(ctx, id, cam.GetInfo(), body.Point); err == nil {
			s.mirrorProperty(name, "cruise_point", strconv.Itoa(body.Point))
			s.recordCommand(name, "ptz point")
		}
	case "home":
		if err = m.Home(ctx, id, cam.GetInfo()); err == nil {
			s.recordCommand(name, "ptz home")
		}
	case "cruise", "tracking":
		if body.On == nil {
			writeJSONError(w, http.StatusBadRequest, body.Action+" requires on")
			return
		}
		if err = s.setPanSwitch(cam, body.Action, *body.On); err == nil {
			s.recordCommand(name, "ptz "+body.Action)
		}
	case "goto":
		writeJSONError(w, http.StatusNotImplemented, body.Action+" is only available for TUTK cameras")
		return
	default:
		writeJSONError(w, http.StatusBadRequest, "action must be move, step, home, cruise, tracking or point")
		return
	}
	if err != nil {
		writePTZError(w, err)
		return
	}
	writeJSON(w, map[string]string{"status": "ok", "camera": name})
}

// stepPosition computes the absolute target for a relative step in a motor
// direction (wyzectl.Swap).
// Observed on HL_PAN3: horizontal grows as the camera turns left
// (0-359, hard stops at both ends, no wraparound) and vertical grows
// as it tilts down (0 = straight up, 180 = straight down). Targets
// are clamped; the firmware clamps further to its mechanical range.
func stepPosition(pos wyzectl.PTZPosition, dir wyzectl.RotationDirection, deg int) (uint8, uint16) {
	v, h := int(pos.Vertical), int(pos.Horizontal)
	switch dir {
	case wyzectl.RotationLeft:
		h += deg
	case wyzectl.RotationRight:
		h -= deg
	case wyzectl.RotationUp:
		v -= deg
	case wyzectl.RotationDown:
		v += deg
	}
	v = min(max(v, 0), 180)
	h = min(max(h, 0), 359)
	return uint8(v), uint16(h)
}

// writePTZError maps wyzectl errors onto HTTP status codes.
func writePTZError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, wyzectl.ErrCameraOffline):
		writeJSONError(w, http.StatusConflict, "camera has no active stream; open the live view and try again")
	case errors.Is(err, wyzeapi.ErrNoWaypoint):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, camcmd.ErrNoRoute):
		writeJSONError(w, http.StatusNotImplemented, err.Error())
	case errors.Is(err, wyzectl.ErrControlNotSupported):
		writeJSONError(w, http.StatusNotImplemented, "this go2rtc build has no Wyze control endpoints")
	default:
		writeJSONError(w, http.StatusBadGateway, err.Error())
	}
}

// handleAPIIgnored lists the operator's ignore list.
func (s *Server) handleAPIIgnored(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	list := s.camMgr.Ignored()
	if list == nil {
		list = []wyzeapi.IgnoredCamera{}
	}
	writeJSON(w, list)
}

// handleAPIIgnoredAction handles POST /api/ignored/{mac}/restore: takes
// the MAC off the list and kicks a rediscovery so the camera comes
// back without waiting for the next refresh. The discovery runs
// asynchronously like the Rediscover button's; the camera_added SSE
// event tells the dashboard when the card is back.
func (s *Server) handleAPIIgnoredAction(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/ignored/")
	parts := strings.SplitN(path, "/", 2)
	mac := parts[0]
	if mac == "" || len(parts) < 2 || parts[1] != "restore" {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	entry, err := s.camMgr.Unignore(mac)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	if evLog := s.Events(); evLog != nil {
		evLog.Record(Event{Kind: "ignore", Camera: entry.Nickname, Message: "restored (" + entry.MAC + ")"})
	}
	if s.onDiscoverReq != nil {
		safe.Go("discover", func() { s.onDiscoverReq(s.rootCtx) })
	}
	writeJSON(w, map[string]any{"status": "ok", "restored": entry})
}

// recordingController is satisfied by recording.Manager. Kept as an
// inline interface (rather than in server.go) so the HTTP handler
// doesn't force the RecordingObserver interface to also expose mutation.
type recordingController interface {
	Start(ctx context.Context, camName string) error
	Stop(camName string)
}

// snapshotWait is how long a tile request waits for a frame before it
// gets a 503. The request to go2rtc keeps going for snapshotProbeTimeout
// after that, since go2rtc dials the camera for the frame and can take
// most of a minute to give up on one that doesn't answer; its verdict
// is what RecordSnapshotError needs, and cutting the request off at 10s
// threw it away (go2rtc logs it with no stream name, so there is no
// other way to hear it). Variables so the tests can shorten them.
var (
	snapshotWait         = 10 * time.Second
	snapshotProbeTimeout = 90 * time.Second
)

// snapshotCall is one frame request to go2rtc, shared by every tile
// request for the camera that arrives while it runs.
type snapshotCall struct {
	done chan struct{}
	jpeg []byte
	err  error
}

// snapshotCalls is the in-flight frame request per camera.
type snapshotCalls struct {
	mu    sync.Mutex
	calls map[string]*snapshotCall
}

// snapshot returns the frame request in flight for a camera, starting
// one when there isn't. The request runs to go2rtc's answer whatever
// the caller does with it, and an error is reported against the camera.
func (s *Server) snapshot(go2rtc *go2rtcmgr.APIClient, name string) *snapshotCall {
	s.snapshots.mu.Lock()
	defer s.snapshots.mu.Unlock()
	if c, ok := s.snapshots.calls[name]; ok {
		return c
	}
	if s.snapshots.calls == nil {
		s.snapshots.calls = make(map[string]*snapshotCall)
	}
	c := &snapshotCall{done: make(chan struct{})}
	s.snapshots.calls[name] = c
	safe.Go(safe.Name{"snapshot", name}, func() {
		// The cleanup runs after a panic too, so later calls do not wait
		// on this one.
		defer func() {
			s.snapshots.mu.Lock()
			delete(s.snapshots.calls, name)
			s.snapshots.mu.Unlock()
			close(c.done)
		}()
		ctx, cancel := context.WithTimeout(s.rootCtx, snapshotProbeTimeout)
		defer cancel()
		c.err = errSnapshotPanic // what a waiter gets if the call panics
		c.jpeg, c.err = go2rtc.GetSnapshot(ctx, name)
		if c.err != nil {
			s.log.Warn().Err(c.err).Str("cam", name).Msg("snapshot failed")
			// The dashboard's tiles pull through here; go2rtc not
			// getting a frame is the camera not answering its dial,
			// so tell the camera.
			if s.camMgr != nil {
				s.camMgr.RecordSnapshotError(s.rootCtx, name, c.err)
			}
			return
		}
		s.KeepSnapshot(name, c.jpeg)
	})
	return c
}

// KeepSnapshot keeps the last picture of a camera for ?cached=1.
func (s *Server) KeepSnapshot(name string, jpeg []byte) {
	s.pictures.Store(name, jpeg)
}

// RefreshSnapshot takes a new picture of a camera for ?cached=1. It does
// not wait for it.
func (s *Server) RefreshSnapshot(name string) {
	if go2rtc := s.go2rtc(); go2rtc != nil {
		s.snapshot(go2rtc, name)
	}
}

// snapshotFrame gives a picture of a camera: a new one, or with cached the
// last one. nil is no picture.
func (s *Server) snapshotFrame(ctx context.Context, cam *camera.Camera, cached bool) []byte {
	if cached {
		if pic, ok := s.pictures.Load(cam.Name()); ok {
			return pic.([]byte)
		}
		if !s.camMgr.AutoWake(cam) {
			return nil
		}
	}
	go2rtc := s.go2rtc()
	if go2rtc == nil {
		return nil
	}
	c := s.snapshot(go2rtc, cam.Name())
	select {
	case <-c.done:
		if c.err == nil {
			return c.jpeg
		}
	case <-time.After(snapshotWait):
	case <-ctx.Done():
	}
	return nil
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/api/snapshot/")
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "camera name required")
		return
	}
	// Known cameras only: go2rtc's frame call creates and starts a
	// stream from whatever source it's given, so an unchecked name
	// ("rtsp://...", "exec:...") must never reach it.
	lensCam, lens, isLens := s.camMgr.LensStream(name)
	if isLens {
		// The camera's own frame needs no video transcode.
		name = lensCam.Name()
	}
	cam := s.camMgr.GetCamera(name)
	if cam == nil {
		writeJSONError(w, http.StatusNotFound, "camera not found")
		return
	}
	jpeg := s.snapshotFrame(r.Context(), cam, r.URL.Query().Get("cached") != "")
	if jpeg == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "snapshot unavailable")
		return
	}
	if isLens {
		part, err := lens.Crop(jpeg)
		if err != nil {
			s.log.Warn().Err(err).Str("cam", name).Msg("cannot cut the snapshot of a lens")
			writeJSONError(w, http.StatusServiceUnavailable, "snapshot unavailable")
			return
		}
		jpeg = part
	}

	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(jpeg)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.renderIndex(w, r)
}

func (s *Server) handleCameraPage(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/camera/")
	if name == "" {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	cam := s.camMgr.GetCamera(name)
	if cam == nil {
		http.NotFound(w, r)
		return
	}
	s.renderCamera(w, r, cam)
}

func (s *Server) handleStreamsM3U8(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")

	fmt.Fprintln(w, "#EXTM3U")
	fmt.Fprintln(w, "#EXT-X-VERSION:3")

	bridgeIP := s.displayHost(r)
	for _, cam := range s.camMgr.Cameras() {
		fmt.Fprintf(w, "#EXTINF:-1,%s\n", cam.GetInfo().Nickname)
		fmt.Fprintf(w, "rtsp://%s:%d/%s\n", bridgeIP, s.cfg.Go2RTCRTSPPort, cam.Name())
		for _, l := range s.camMgr.Lenses(cam) {
			fmt.Fprintf(w, "#EXTINF:-1,%s\n", l.Nickname)
			fmt.Fprintf(w, "rtsp://%s:%d/%s\n", bridgeIP, s.cfg.Go2RTCRTSPPort, l.Stream)
		}
	}
}

func (s *Server) handleStreamM3U8(w http.ResponseWriter, r *http.Request) {
	// /api/streams/{name}.m3u8 or /stream/{name}.m3u8
	path := r.URL.Path
	path = strings.TrimPrefix(path, "/api/streams/")
	path = strings.TrimPrefix(path, "/stream/")
	name := strings.TrimSuffix(path, ".m3u8")

	nickname := ""
	if cam := s.camMgr.GetCamera(name); cam != nil {
		nickname = cam.GetInfo().Nickname
	} else if _, lens, ok := s.camMgr.LensStream(name); ok {
		nickname = lens.Nickname
	} else {
		http.NotFound(w, r)
		return
	}

	bridgeIP := s.displayHost(r)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	fmt.Fprintln(w, "#EXTM3U")
	fmt.Fprintln(w, "#EXT-X-VERSION:3")
	fmt.Fprintf(w, "#EXTINF:-1,%s\n", nickname)
	fmt.Fprintf(w, "rtsp://%s:%d/%s\n", bridgeIP, s.cfg.Go2RTCRTSPPort, name)
}

func writeJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

// writeJSONError emits {"error":"..."} with the given status code.
// Use for /api/* handlers so clients get a consistent error shape.
func writeJSONError(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}
