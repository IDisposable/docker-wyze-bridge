package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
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
//	PUT /control/{cam}/setting/{name}  {"value":1,"lenses":2}
//	    replies as nightvision; 501 when the camera does not have it
//	GET /control/{cam}/prowritable  the camera's ProWritable JSON
//
// mode is auto, on or off. name is a key of gwell.Settings, with value 0
// or 1, or 1 to 100 for motion_sensitivity. lenses is how many lenses the camera has (1 or 2, default 1); a
// set changes all of them.
const (
	ctlGetCap = 60 * time.Second
	ctlSetCap = 90 * time.Second
)

var lensModes = []string{"auto", "off", "on"}

func (p *proxy) controlRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /control/{cam}/nightvision", p.getNightView)
	mux.HandleFunc("PUT /control/{cam}/nightvision", p.putNightView)
	mux.HandleFunc("PUT /control/{cam}/setting/{name}", p.putSetting)
	mux.HandleFunc("GET /control/{cam}/prowritable", p.getProWritable)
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
		Mode   string `json:"mode"`
		Lenses int    `json:"lenses"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad body")
		return
	}
	mode := -1
	for i, m := range lensModes {
		if strings.EqualFold(req.Mode, m) {
			mode = i
		}
	}
	if req.Lenses == 0 {
		req.Lenses = 1
	}
	if mode < 0 || req.Lenses < 1 || req.Lenses > 2 {
		writeJSONError(w, http.StatusBadRequest, "mode must be auto, on or off; lenses 1 or 2")
		return
	}
	p.set(w, r, id, gwell.NightViewMode, req.Lenses, mode)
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
		writeJSONError(w, http.StatusBadRequest, "value must be 0 or 1, or 1 to 100 for a sensitivity; lenses 1 or 2")
		return
	}
	p.set(w, r, id, setting, req.Lenses, req.Value)
}

func (p *proxy) set(w http.ResponseWriter, r *http.Request, id string, setting gwell.Setting, lenses, value int) {
	ctx, cancel := context.WithTimeout(r.Context(), ctlSetCap)
	defer cancel()
	res, err := p.ctl.Set(ctx, id, setting, lenses, value)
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
