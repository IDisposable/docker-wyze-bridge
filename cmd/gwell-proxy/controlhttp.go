package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
)

// The control API, on the same loopback listener as /stream:
//
//	GET /control/{cam}/nightvision?lenses=N  {"value":514,"modes":["on","on"]}
//	PUT /control/{cam}/nightvision  {"mode":"on","lenses":2}
//	    200 {"before":0,"target":514,"value":514}
//	    504 the same body with "error" when no read showed the value
//	PUT /control/{cam}/nightvision  {"modes":["","on"]}
//	    a mode for each lens, in one write; "" keeps the lens as it is
//	PUT /control/{cam}/setting/{name}  {"value":1,"lenses":2}
//	    replies as nightvision; 501 when the camera does not have it
//	GET /control/{cam}/settings  {"night_vision":2,"irled":1}
//	    each setting that the camera has, from its first lens
//	GET /control/{cam}/prowritable  the camera's ProWritable JSON
//	POST /control/{cam}/resetposition  200 {}
//	    a GW_DUO turns to its end stops and back
//	POST /control/{cam}/reply  {"index":0}
//	    a doorbell that streams says a quick reply, 0 to 4; replies as ptz
//
// mode is auto, on or off. name is a key of gwell.Settings, with value 0
// or 1, 1 to 100 for motion_sensitivity, or 0 to 4 for motion_level.
// lenses is how many lenses the camera has (1 or 2, default 1); a set with
// it changes all of them. Lens 1 of a Cam Pan Duo is the pan lens.
const (
	ctlGetCap = 60 * time.Second
	ctlSetCap = 90 * time.Second
)

var lensModes = []string{"auto", "off", "on"}

func (p *proxy) controlRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /control/{cam}/nightvision", p.getNightView)
	mux.HandleFunc("PUT /control/{cam}/nightvision", p.putNightView)
	mux.HandleFunc("PUT /control/{cam}/setting/{name}", p.putSetting)
	mux.HandleFunc("GET /control/{cam}/settings", p.getSettings)
	mux.HandleFunc("GET /control/{cam}/prowritable", p.getProWritable)
	mux.HandleFunc("POST /control/{cam}/resetposition", p.postResetPosition)
	if p.ptz != nil {
		mux.HandleFunc("POST /control/{cam}/ptz", p.postPTZ)
		mux.HandleFunc("POST /control/{cam}/reply", p.postReply)
	}
}

func controlCam(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := strings.ToUpper(r.PathValue("cam"))
	if !cameraIDPattern.MatchString(id) {
		writeJSONError(w, http.StatusBadRequest, "bad camera id")
		return "", false
	}
	return id, true
}

func parseLenses(s string) (int, bool) {
	if s == "" {
		return 1, true
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && (n == 1 || n == 2)
}

func modesOf(v, lenses int) []string {
	out := make([]string, lenses)
	for i := range out {
		out[i] = lensModes[(v>>(8*i))&0xff]
	}
	return out
}

func (p *proxy) getNightView(w http.ResponseWriter, r *http.Request) {
	id, ok := controlCam(w, r)
	if !ok {
		return
	}
	lenses, ok := parseLenses(r.URL.Query().Get("lenses"))
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "lenses must be 1 or 2")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ctlGetCap)
	defer cancel()
	v, err := p.ctl.NightView(ctx, id)
	if err != nil {
		writeControlError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"value": v, "modes": modesOf(v, lenses)})
}

func (p *proxy) putNightView(w http.ResponseWriter, r *http.Request) {
	id, ok := controlCam(w, r)
	if !ok {
		return
	}
	var req struct {
		Mode   string   `json:"mode"`
		Lenses int      `json:"lenses"`
		Modes  []string `json:"modes"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad body")
		return
	}
	if req.Modes != nil {
		modes, ok := parseModes(req.Modes)
		if !ok || req.Mode != "" || req.Lenses != 0 {
			writeJSONError(w, http.StatusBadRequest, `modes must be 1 or 2 of auto, on, off or "", not all "", with no mode and no lenses`)
			return
		}
		p.set(w, r, id, gwell.NightViewMode, func(v int) int {
			for lens, m := range modes {
				if m >= 0 {
					v = gwell.NightViewMode.WithLens(v, lens, m)
				}
			}
			return v
		})
		return
	}
	mode := parseMode(req.Mode)
	if req.Lenses == 0 {
		req.Lenses = 1
	}
	if mode < 0 || req.Lenses < 1 || req.Lenses > 2 {
		writeJSONError(w, http.StatusBadRequest, "mode must be auto, on or off; lenses 1 or 2")
		return
	}
	p.set(w, r, id, gwell.NightViewMode, func(v int) int { return gwell.NightViewMode.With(v, req.Lenses, mode) })
}

// parseMode gives the number of a mode, or -1.
func parseMode(s string) int {
	return slices.IndexFunc(lensModes, func(m string) bool { return strings.EqualFold(s, m) })
}

// parseModes gives a mode for each lens; -1 keeps the lens as it is.
func parseModes(names []string) ([]int, bool) {
	if len(names) < 1 || len(names) > 2 {
		return nil, false
	}
	modes := make([]int, len(names))
	change := false
	for i, name := range names {
		modes[i] = parseMode(name)
		if modes[i] < 0 && name != "" {
			return nil, false
		}
		change = change || modes[i] >= 0
	}
	return modes, change
}

func (p *proxy) putSetting(w http.ResponseWriter, r *http.Request) {
	id, ok := controlCam(w, r)
	if !ok {
		return
	}
	setting, ok := gwell.Settings[r.PathValue("name")]
	if !ok {
		writeJSONError(w, http.StatusNotFound, "unknown setting")
		return
	}
	req := struct {
		Value  int `json:"value"`
		Lenses int `json:"lenses"`
	}{Value: -1, Lenses: 1}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil ||
		!setting.Takes(req.Value) || req.Lenses < 1 || req.Lenses > 2 {
		writeJSONError(w, http.StatusBadRequest, "value is out of range, or lenses is not 1 or 2")
		return
	}
	p.set(w, r, id, setting, func(v int) int { return setting.With(v, req.Lenses, req.Value) })
}

func (p *proxy) set(w http.ResponseWriter, r *http.Request, id string, setting gwell.Setting, next func(int) int) {
	ctx, cancel := context.WithTimeout(r.Context(), ctlSetCap)
	defer cancel()
	res, err := p.ctl.Set(ctx, id, setting, next)
	switch {
	case errors.Is(err, errUnconfirmed):
		writeJSON(w, http.StatusGatewayTimeout, map[string]any{
			"error": err.Error(), "before": res.Before, "target": res.Target, "value": res.Value,
		})
	case err != nil:
		writeControlError(w, err)
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

// getSettings is for a page that opens. The page starts the camera's video at
// the same time, and a control handshake before the video's would delay the
// picture by handshakeGap, so the read waits for the video.
func (p *proxy) getSettings(w http.ResponseWriter, r *http.Request) {
	id, ok := controlCam(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ctlGetCap+videoGrace+videoWait)
	defer cancel()
	if !p.waitVideo(ctx) {
		return
	}
	js, err := p.ctl.ProWritable(ctx, id)
	if err != nil {
		writeControlError(w, err)
		return
	}
	out := map[string]int{}
	if v, err := gwell.NightViewMode.Read(js); err == nil {
		out["night_vision"] = gwell.NightViewMode.First(v)
	}
	for name, s := range gwell.Settings {
		if v, err := s.Read(js); err == nil {
			out[name] = s.First(v)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// Variables so tests can shorten them.
var (
	videoGrace = 2 * time.Second  // for a reader to attach
	videoWait  = 30 * time.Second // for the first frame
)

// waitVideo waits until no stream with a reader is before its first frame.
// It returns false when ctx ends, and true after videoWait at the latest: a
// camera that is off must not stop the settings of the others.
func (p *proxy) waitVideo(ctx context.Context) bool {
	end := time.Now().Add(videoGrace + videoWait)
	for wait := videoGrace; ; wait = videoGrace / 4 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
		if !p.videoStarting() || time.Now().After(end) {
			return true
		}
	}
}

func (p *proxy) videoStarting() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, h := range p.hubs {
		if since := h.stats.activeSince.Load(); since != 0 && h.stats.lastData.Load() < since {
			return true
		}
	}
	return false
}

func (p *proxy) getProWritable(w http.ResponseWriter, r *http.Request) {
	id, ok := controlCam(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ctlGetCap)
	defer cancel()
	js, err := p.ctl.ProWritable(ctx, id)
	if err != nil {
		writeControlError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(js)
}

func (p *proxy) postResetPosition(w http.ResponseWriter, r *http.Request) {
	id, ok := controlCam(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ctlSetCap)
	defer cancel()
	if err := p.ctl.ResetPosition(ctx, id); err != nil {
		writeControlError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct{}{})
}

func writeControlError(w http.ResponseWriter, err error) {
	code := http.StatusBadGateway
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, gwell.ErrNoAck), errors.Is(err, gwell.ErrNoReply):
		code = http.StatusGatewayTimeout
	case errors.Is(err, errShimNotFound), errors.Is(err, gwell.ErrNoDevice):
		code = http.StatusNotFound
	case errors.Is(err, gwell.ErrNoSetting):
		code = http.StatusNotImplemented
	}
	writeJSONError(w, code, err.Error())
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
