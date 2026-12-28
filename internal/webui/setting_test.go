package webui

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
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
		if r.URL.Path == "/api/wyze/light" {
			w.Write([]byte(`{"on":true,"brightness":30}`))
			return
		}
		query = r.URL.Path + "?" + r.URL.RawQuery
		w.Write([]byte(`{"1":2,"2":3,"3":120,"5":20,"6":1,"7":2,"8":1,"13":1,"23":255,"21":0,"50":2}`))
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
		"time_watermark": "on", "motion_sensitivity": "100", "spotlight": "on", "spotlight_brightness": "30",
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

type settingsCloud struct {
	*fakeCloud
	settings map[string]string
	err      error
}

func (c settingsCloud) GetDeviceSettings(wyzeapi.CameraInfo) (map[string]string, error) {
	return c.settings, c.err
}

func TestHandleSettings_Cloud(t *testing.T) {
	srv, _ := testServer(t)
	injectCam(srv, "pan4", "HL_PAN4")
	injectCam(srv, "og", "GW_WC")
	get := func(name string) (int, string) {
		w := httptest.NewRecorder()
		srv.handleAPICameraAction(w, httptest.NewRequest("GET", "/api/cameras/"+name+"/settings", nil))
		return w.Code, w.Body.String()
	}
	srv.cloud = settingsCloud{fakeCloud: &fakeCloud{}, settings: map[string]string{"night_trigger": "dusk"}}
	if code, body := get("pan4"); code != http.StatusOK || !strings.Contains(body, `"night_trigger":"dusk"`) {
		t.Errorf("pan4: %d %s", code, body)
	}
	if code, _ := get("og"); code != http.StatusNotImplemented {
		t.Errorf("og: %d", code)
	}
	w := httptest.NewRecorder()
	srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/pan4", nil))
	if !strings.Contains(w.Body.String(), `id="settings-state"`) {
		t.Error("the Pan v4 page does not read the settings")
	}

	// Not a 502 or 409: the page tries those again.
	srv.cloud = settingsCloud{fakeCloud: &fakeCloud{}, err: errors.New("cloud down")}
	if code, _ := get("pan4"); code != http.StatusServiceUnavailable {
		t.Errorf("cloud error: %d", code)
	}
}

type readGwell struct {
	nopGwell
	read map[string]int
	err  error
}

func (g readGwell) Settings(context.Context, string) (map[string]int, error) { return g.read, g.err }

func TestHandleSettings_Gwell(t *testing.T) {
	srv, _ := testServer(t)
	injectCam(srv, "door", "GW_BE1")
	get := func() (int, string) {
		w := httptest.NewRecorder()
		srv.handleAPICameraAction(w, httptest.NewRequest("GET", "/api/cameras/door/settings", nil))
		return w.Code, w.Body.String()
	}
	srv.gwell = readGwell{read: map[string]int{"motion_level": 0, "wdr": 1}}
	if code, body := get(); code != http.StatusOK || !strings.Contains(body, `"motion_level":"5"`) || !strings.Contains(body, `"wdr":"on"`) {
		t.Errorf("door: %d %s", code, body)
	}
	w := httptest.NewRecorder()
	srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/door", nil))
	for _, want := range []string{`id="settings-state"`, `data-property="motion_level"`, `data-property="wdr"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("the page has no %s", want)
		}
	}
	// The OG has settings on both.
	injectCam(srv, "og", "GW_GC1")
	srv.cloud = settingsCloud{fakeCloud: &fakeCloud{}, settings: map[string]string{"spotlight_brightness": "40"}}
	srv.gwell = readGwell{read: map[string]int{"rotate": 1}}
	w = httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("GET", "/api/cameras/og/settings", nil))
	if body := w.Body.String(); !strings.Contains(body, `"rotate":"on"`) || !strings.Contains(body, `"spotlight_brightness":"40"`) {
		t.Errorf("og: %d %s", w.Code, body)
	}

	srv.gwell = readGwell{err: errors.New("no reply")}
	if code, _ := get(); code != http.StatusServiceUnavailable {
		t.Errorf("error: %d", code)
	}
}

type alertCloud struct{ *fakeCloud }

func (alertCloud) GetAlertSwitches(wyzeapi.CameraInfo) (map[string]string, error) {
	return map[string]string{"notifications": "on", "rotate": "off"}, nil
}

func TestHandleSettings_Alerts(t *testing.T) {
	srv, _ := testServer(t)
	injectCam(srv, "bell", "GW_DBD")
	srv.gwell = readGwell{read: map[string]int{"rotate": 1}}
	srv.cloud = alertCloud{&fakeCloud{}}
	mirrored := make(chan map[string]string, 1)
	srv.OnSettingsRead(func(cam string, settings map[string]string) {
		if cam == "bell" {
			mirrored <- settings
		}
	})
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("GET", "/api/cameras/bell/settings", nil))
	var body struct{ Settings map[string]string }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"rotate": "on", "notifications": "on"}
	if !maps.Equal(body.Settings, want) {
		t.Errorf("settings %v, want %v", body.Settings, want)
	}
	if got := <-mirrored; !maps.Equal(got, want) {
		t.Errorf("mirrored %v, want %v", got, want)
	}
}

func TestSettingsDrawer(t *testing.T) {
	srv, _ := testServer(t)
	srv.cloud = &fakeCloud{}
	page := func(name, model string) string {
		injectCam(srv, name, model)
		w := httptest.NewRecorder()
		srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/"+name, nil))
		return w.Body.String()
	}
	v4 := page("v4", "HL_CAM4")
	for _, want := range []string{
		`id="drawer-btn"`, `id="camera-settings"`, `>Picture</button>`, `>Detection</button>`,
		`data-property="time_watermark" data-value="on"`,
		`data-property="motion_sensitivity" autocomplete="off"><input type="number" min="1" max="100"`,
		`<div class="control" data-control="night_trigger" hidden>`,
		`data-action="photo"`, `class="reboot-btn`,
	} {
		if !strings.Contains(v4, want) {
			t.Errorf("the V4 page has no %s", want)
		}
	}
	if strings.Contains(v4, `data-property="siren"`) {
		t.Error("the siren is on the page with SIREN_ENABLED off")
	}
	srv.cfg.SirenEnabled = true
	if v4 = page("v4", "HL_CAM4"); !strings.Contains(v4, `data-property="siren" data-value="on" data-confirm=": Sound the siren?"`) {
		t.Error("the V4 page has no siren with a question")
	}
	if strings.Contains(v4, `class="ptz"`) {
		t.Error("the V4 page has a pan pad")
	}
	if pan := page("pan", "HL_PAN3"); !strings.Contains(pan, `aria-selected="true">Pan / Tilt</button>`) || !strings.Contains(pan, `class="ptz"`) {
		t.Error("the Pan v3 page has no pan pad")
	}
	bulb := page("bulb", "HL_BCP")
	if !strings.Contains(bulb, `data-property="bulb_color" autocomplete="off"><input type="color" required`) {
		t.Error("the Bulb Cam Pan page has no color field")
	}
	if strings.Contains(bulb, `data-action="photo"`) || strings.Contains(bulb, `data-property="fps"`) {
		t.Error("the Bulb Cam Pan page has TUTK controls")
	}
}
