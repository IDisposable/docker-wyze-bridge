package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
)

func getSettings(srv *Server) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("GET", "/api/cameras/kitchen/settings", nil))
	return w
}

func TestHandleSettings_MapsParams(t *testing.T) {
	// 1 is the normal image and 2 flipped; night vision 3 is auto. A
	// switch is 1 on and 2 off; 0 is not a value.
	var query string
	g2r := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/wyze/ir_groups" {
			w.Write([]byte(`{"far":false,"near":true}`))
			return
		}
		if r.URL.Path == "/api/wyze/night_trigger" {
			w.Write([]byte(`{"trigger":"dusk"}`))
			return
		}
		query = r.URL.Path + "?" + r.URL.RawQuery
		w.Write([]byte(`{"1":2,"2":3,"3":120,"5":20,"6":1,"7":2,"13":1,"21":0,"50":2}`))
	}))
	t.Cleanup(g2r.Close)
	srv, _ := testServer(t)
	srv.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(g2r.URL, zerolog.Nop()))
	injectStreamingCamera(srv, "kitchen")

	w := getSettings(srv)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if query != "/api/wyze/params?src=kitchen" {
		t.Errorf("go2rtc query = %q, want no wake", query)
	}
	var body struct {
		Settings map[string]string `json:"settings"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"hor_flip": "off", "ver_flip": "on", "night_vision": "auto",
		"status_light": "off", "motion_detection": "on", "irled": "on",
		"bitrate": "120", "fps": "20", "ir_range": "near", "night_trigger": "dusk",
	}
	if len(body.Settings) != len(want) {
		t.Errorf("settings = %v, want %v", body.Settings, want)
	}
	for k, v := range want {
		if body.Settings[k] != v {
			t.Errorf("%s = %q, want %q", k, body.Settings[k], v)
		}
	}
}

func TestHandleSettings_Errors(t *testing.T) {
	g2r := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no active TUTK session for src", http.StatusNotFound)
	}))
	t.Cleanup(g2r.Close)
	srv, _ := testServer(t)
	srv.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(g2r.URL, zerolog.Nop()))
	injectStreamingCamera(srv, "kitchen")
	w := getSettings(srv)
	if w.Code != http.StatusConflict {
		t.Errorf("no session: status = %d, want 409", w.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["error"] == "" {
		t.Errorf("error body is not JSON: %s", w.Body.String())
	}

	w = httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("POST", "/api/cameras/kitchen/settings", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: status = %d, want 405", w.Code)
	}
}
