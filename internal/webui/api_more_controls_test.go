package webui

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func postAction(srv *Server, cam, action, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("POST", "/api/cameras/"+cam+"/"+action, bytes.NewBufferString(body)))
	return w
}

// mirrorLog collects the WebUI's MQTT mirror calls.
type mirrorLog struct {
	mu   sync.Mutex
	got  []string
	done chan struct{}
}

func watchMirror(srv *Server) *mirrorLog {
	m := &mirrorLog{done: make(chan struct{}, 8)}
	srv.OnPropertySet(func(cam, prop, val string) {
		m.mu.Lock()
		m.got = append(m.got, cam+":"+prop+"="+val)
		m.mu.Unlock()
		m.done <- struct{}{}
	})
	return m
}

func (m *mirrorLog) wait(t *testing.T) []string {
	t.Helper()
	select {
	case <-m.done:
	case <-time.After(2 * time.Second):
		t.Fatal("no MQTT mirror call")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.got...)
}

func TestHandleAPICameraAction_SirenNeedsSirenEnabled(t *testing.T) {
	// The siren is off unless SIREN_ENABLED, under both names. When on,
	// it is mirrored to the MQTT "alarm" topic.
	srv, _ := testServer(t)
	cloud := &fakeCloud{}
	srv.cloud = cloud
	injectStreamingCamera(srv, "kitchen")
	mirror := watchMirror(srv)

	for _, body := range []string{`{"property":"siren","value":"on"}`, `{"property":"alarm","value":"on"}`} {
		if w := postProperty(srv, body); w.Code != http.StatusForbidden {
			t.Errorf("%s with SIREN_ENABLED off: status = %d, want 403", body, w.Code)
		}
	}
	if len(cloud.actions) != 0 {
		t.Fatalf("siren reached the cloud: %v", cloud.actions)
	}

	srv.cfg.SirenEnabled = true
	if w := postProperty(srv, `{"property":"alarm","value":"on"}`); w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if got := mirror.wait(t); len(got) != 1 || got[0] != "kitchen:alarm=on" {
		t.Errorf("MQTT mirror got %v", got)
	}
}

func TestHandleAPICameraAction_Press(t *testing.T) {
	srv, _ := testServer(t)
	srv.cloud = &fakeCloud{}
	srv.camMgr.InjectCamera("bell", camera.NewCamera(wyzeapi.CameraInfo{Name: "bell", Model: "ME_DB1", MAC: "AABBCCDDEE31"}, "hd", true, false))
	w := httptest.NewRecorder()
	srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/bell", nil))
	for want, on := range map[string]bool{
		`data-action="property" data-body='{"property":"quick_reply","value":"help"}'`: true,
		`"value":"tone"`: false,
		`data-property="ring_chime" autocomplete`: true,
		`data-property="quick_reply"`:             false,
	} {
		if strings.Contains(w.Body.String(), want) != on {
			t.Errorf("page has %s = %v, want %v", want, !on, on)
		}
	}
	mirror := watchMirror(srv)
	for _, body := range []string{`{"property":"quick_reply","value":"help"}`, `{"property":"power_saving","value":"on"}`} {
		if w := postAction(srv, "bell", "property", body); w.Code != http.StatusOK {
			t.Errorf("%s: status = %d body=%s", body, w.Code, w.Body.String())
		}
	}
	if got := mirror.wait(t); len(got) != 1 || got[0] != "bell:power_saving=on" {
		t.Errorf("MQTT mirror got %v", got)
	}
}

func TestHandleAPICameraAction_GarageDoor(t *testing.T) {
	srv, _ := testServer(t)
	cloud := &fakeCloud{}
	srv.cloud = cloud
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "garage", Nickname: "Garage", Model: "WYZE_CAKP2JFUS", MAC: "AABBCCDDEE21", Dongle: "HL_CGDC"}, "hd", true, false)
	srv.camMgr.InjectCamera("garage", cam)
	page := func() bool {
		w := httptest.NewRecorder()
		srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/garage", nil))
		return strings.Contains(w.Body.String(), `data-property="garage_door"`)
	}
	if w := postAction(srv, "garage", "property", `{"property":"garage_door","value":"open"}`); w.Code != http.StatusForbidden || len(cloud.actions) != 0 || page() {
		t.Errorf("GARAGE_ENABLED off: status = %d, cloud %v", w.Code, cloud.actions)
	}
	srv.cfg.GarageEnabled = true
	mirror := watchMirror(srv)
	if w := postAction(srv, "garage", "property", `{"property":"garage_door","value":"open"}`); w.Code != http.StatusOK || !page() {
		t.Errorf("status = %d body=%s", w.Code, w.Body.String())
	}
	if got := mirror.wait(t); len(got) != 1 || got[0] != "garage:garage_door=opening" {
		t.Errorf("MQTT mirror got %v", got)
	}
	if len(cloud.actions) != 1 || cloud.actions[0] != "garage:door open=true" {
		t.Errorf("cloud %v", cloud.actions)
	}
	cloud.fail = wyzeapi.ErrGarageMoving
	if w := postAction(srv, "garage", "property", `{"property":"garage_door","value":"close"}`); w.Code != http.StatusServiceUnavailable {
		t.Errorf("moving: status = %d", w.Code)
	}
}

func TestHandleAPICameraAction_Power(t *testing.T) {
	// Power goes to the cloud as power_on / power_off, sets the camera's
	// power and is mirrored to MQTT. Bad input is a 400, a cloud failure
	// a 502 and no cloud a 503.
	srv, _ := testServer(t)
	cloud := &fakeCloud{}
	srv.cloud = cloud
	cam := injectStreamingCamera(srv, "kitchen")
	mirror := watchMirror(srv)

	if w := postAction(srv, "kitchen", "power", `{"state":"off"}`); w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if len(cloud.actions) != 1 || cloud.actions[0] != "kitchen:power_off" {
		t.Errorf("cloud actions = %v", cloud.actions)
	}
	if got := cam.GetInfo().Power; got != "off" {
		t.Errorf("camera power = %q, want off", got)
	}
	if got := mirror.wait(t); len(got) != 1 || got[0] != "kitchen:power=off" {
		t.Errorf("MQTT mirror got %v", got)
	}

	for _, body := range []string{`{"state":"restart"}`, `not json`} {
		if w := postAction(srv, "kitchen", "power", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", body, w.Code)
		}
	}
	cloud.fail = errors.New("offline")
	if w := postAction(srv, "kitchen", "power", `{"state":"on"}`); w.Code != http.StatusBadGateway {
		t.Errorf("cloud failure: status = %d, want 502", w.Code)
	}
	srv.cloud = nil
	if w := postAction(srv, "kitchen", "power", `{"state":"on"}`); w.Code != http.StatusServiceUnavailable {
		t.Errorf("no cloud: status = %d, want 503", w.Code)
	}
}

func TestHandleAPICameraAction_Stream(t *testing.T) {
	srv, _ := testServer(t)
	injectStreamingCamera(srv, "kitchen")
	for body, want := range map[string]int{
		`{"action":"stop"}`:  http.StatusOK,
		`{"action":"start"}`: http.StatusOK,
		`{"action":"pause"}`: http.StatusBadRequest,
		`not json`:           http.StatusBadRequest,
	} {
		if w := postAction(srv, "kitchen", "stream", body); w.Code != want {
			t.Errorf("%s: status = %d, want %d", body, w.Code, want)
		}
	}
}

func TestHandleAPICameraAction_Photo(t *testing.T) {
	// Take photo goes over the TUTK session; a WebRTC camera has none.
	srv, calls := ptzServer(t, false)
	injectCam(srv, "pan", "HL_PAN3")
	if w := postAction(srv, "pan", "photo", ""); w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if len(*calls) != 1 || (*calls)[0].path != "/api/wyze/take_photo" || (*calls)[0].src != "pan" {
		t.Errorf("calls = %+v", *calls)
	}

	door := camera.NewCamera(wyzeapi.CameraInfo{Name: "door", Model: "AN_RDB1", MAC: "AABBCCDDEE20"}, "hd", true, false)
	srv.camMgr.InjectCamera("door", door)
	if w := postAction(srv, "door", "photo", ""); w.Code != http.StatusNotImplemented {
		t.Errorf("WebRTC camera: status = %d, want 501", w.Code)
	}
}

func TestPTZ_CruiseTrackingAndPoint(t *testing.T) {
	// Cruise and tracking send on/off and mirror it; point goes to the
	// stored cruise point and is a 404 past the stored ones.
	var mu sync.Mutex
	var calls []string
	g2r := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/api/wyze/cruise_points" && r.Method == http.MethodGet {
			w.Write([]byte(`{"points":[{"vertical":10,"horizontal":20,"time":0},{"vertical":30,"horizontal":40,"time":0}]}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(g2r.Close)
	srv, _ := testServer(t)
	srv.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(g2r.URL, zerolog.Nop()))
	injectCam(srv, "pan", "HL_PAN3")
	mirror := watchMirror(srv)

	if w := doPTZ(srv, "POST", "pan", `{"action":"cruise","on":true}`); w.Code != http.StatusOK {
		t.Fatalf("cruise: %d %s", w.Code, w.Body)
	}
	if got := mirror.wait(t); got[len(got)-1] != "pan:pan_cruise=on" {
		t.Errorf("mirror = %v", got)
	}
	if w := doPTZ(srv, "POST", "pan", `{"action":"tracking","on":false}`); w.Code != http.StatusOK {
		t.Fatalf("tracking: %d %s", w.Code, w.Body)
	}
	if got := mirror.wait(t); got[len(got)-1] != "pan:motion_tracking=off" {
		t.Errorf("mirror = %v", got)
	}
	if w := doPTZ(srv, "POST", "pan", `{"action":"cruise"}`); w.Code != http.StatusBadRequest {
		t.Errorf("cruise without on: %d, want 400", w.Code)
	}
	if w := doPTZ(srv, "POST", "pan", `{"action":"point","point":2}`); w.Code != http.StatusOK {
		t.Fatalf("point: %d %s", w.Code, w.Body)
	}
	if got := mirror.wait(t); got[len(got)-1] != "pan:cruise_point=2" {
		t.Errorf("mirror = %v", got)
	}
	if w := doPTZ(srv, "POST", "pan", `{"action":"point","point":3}`); w.Code != http.StatusNotFound {
		t.Errorf("point past stored: %d, want 404", w.Code)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"POST /api/wyze/pan_cruise", "POST /api/wyze/motion_tracking",
		"GET /api/wyze/cruise_points", "POST /api/wyze/ptz_position",
		"GET /api/wyze/cruise_points",
	}
	if strings.Join(calls, ",") != strings.Join(want, ",") {
		t.Errorf("go2rtc calls = %v, want %v", calls, want)
	}
}

func TestHandleAPISidecar(t *testing.T) {
	srv, _ := testServer(t)
	restarted := make(chan string, 1)
	srv.AddSidecar(Sidecar{Name: "go2rtc", Label: "go2rtc", Restart: func() error {
		restarted <- "go2rtc"
		return nil
	}})
	do := func(method, path string) int {
		w := httptest.NewRecorder()
		srv.handleAPISidecar(w, httptest.NewRequest(method, path, nil))
		return w.Code
	}
	if code := do("POST", "/api/sidecars/go2rtc/restart"); code != http.StatusOK {
		t.Fatalf("restart: %d", code)
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatal("restart not called")
	}
	for path, want := range map[string]int{
		"/api/sidecars/gwell_proxy/restart": http.StatusNotFound,
		"/api/sidecars/go2rtc/stop":         http.StatusNotFound,
	} {
		if code := do("POST", path); code != want {
			t.Errorf("POST %s: %d, want %d", path, code, want)
		}
	}
	if code := do("GET", "/api/sidecars/go2rtc/restart"); code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d, want 405", code)
	}
}

func TestRenderCamera_MQTTControls(t *testing.T) {
	// A TUTK pan camera shows every TUTK and pan control; the siren only
	// with SIREN_ENABLED; power and notifications only with the cloud.
	srv, _ := testServer(t)
	injectCam(srv, "pan", "HL_PAN3")
	page := func() string {
		w := httptest.NewRecorder()
		srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/pan", nil))
		return w.Body.String()
	}
	body := page()
	for _, want := range []string{
		`data-property="status_light" data-value="on"`,
		`data-property="irled" data-value="off"`,
		`data-property="motion_tagging" data-value="on"`,
		`data-property="motion_detection" data-value="on"`,
		`class="prop-num" data-cam="pan" data-property="bitrate"`,
		`class="prop-num" data-cam="pan" data-property="fps"`,
		`data-action="photo"`,
		`data-action="stream"`,
		`data-action="audio"`,
		`data-property="pan_cruise" data-value="on"`,
		`data-property="motion_tracking" data-value="off"`,
		`data-body='{"action":"point","point":4}'`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("detail page missing %q", want)
		}
	}
	for _, absent := range []string{`data-property="siren"`, `data-action="power"`, `data-property="notifications"`} {
		if strings.Contains(body, absent) {
			t.Errorf("detail page has %q without SIREN_ENABLED or the cloud", absent)
		}
	}

	srv.cfg.SirenEnabled = true
	srv.cloud = &fakeCloud{}
	body = page()
	for _, want := range []string{`data-property="siren" data-value="on"`, `data-action="power"`, `data-property="notifications" data-value="off"`} {
		if !strings.Contains(body, want) {
			t.Errorf("detail page missing %q", want)
		}
	}
}
