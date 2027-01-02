package webui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// fakeCloud records what the handlers asked the Wyze cloud to do.
type fakeCloud struct {
	mu      sync.Mutex
	props   []string
	actions []string
	fail    error
}

func (f *fakeCloud) SetProperty(cam wyzeapi.CameraInfo, pid, pvalue string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.props = append(f.props, cam.Name+":"+pid+"="+pvalue)
	return nil
}

func (f *fakeCloud) RunAction(cam wyzeapi.CameraInfo, action string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.actions = append(f.actions, cam.Name+":"+action)
	return nil
}

func (f *fakeCloud) SetDeviceSetting(cam wyzeapi.CameraInfo, name, value string) error {
	return f.SetProperty(cam, name, value)
}

func (f *fakeCloud) MoveGarageDoor(cam wyzeapi.CameraInfo, open bool) error {
	return f.RunAction(cam, fmt.Sprintf("door open=%v", open))
}

func (f *fakeCloud) propCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.props...)
}

func postProperty(srv *Server, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("POST", "/api/cameras/kitchen/property", bytes.NewBufferString(body)))
	return w
}

func TestHandleAPICameraAction_Property(t *testing.T) {
	// A cloud-only setting goes to the cloud with the right IDs. The
	// published value is echoed, mirrored to MQTT and logged. Bad input
	// is a 400 before anything is sent; a cloud failure is a 502; a
	// setting with no path for the camera is a 503.
	srv, _ := testServer(t)
	cloud := &fakeCloud{}
	srv.cloud = cloud
	srv.SetMetricsSources(nil, nil, nil, NewEventLog(10))
	injectStreamingCamera(srv, "kitchen")
	var mu sync.Mutex
	var mirrored []string
	done := make(chan struct{}, 4)
	srv.OnPropertySet(func(cam, prop, val string) {
		mu.Lock()
		mirrored = append(mirrored, cam+":"+prop+"="+val)
		mu.Unlock()
		done <- struct{}{}
	})

	w := postProperty(srv, `{"property":"motion_detection","value":"on"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"value":"on"`) {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	<-done
	if got := cloud.propCalls(); len(got) != 2 || got[0] != "kitchen:P1047=1" || got[1] != "kitchen:P1001=1" {
		t.Errorf("cloud got %v", got)
	}
	mu.Lock()
	if len(mirrored) != 1 || mirrored[0] != "kitchen:motion_detection=on" {
		t.Errorf("MQTT mirror got %v", mirrored)
	}
	mu.Unlock()
	if ev := srv.Events().Snapshot(); len(ev) != 1 || ev[0].Kind != "command" {
		t.Errorf("events = %+v", ev)
	}

	for _, body := range []string{`{"property":"nope","value":"on"}`, `{"property":"hor_flip","value":"sideways"}`, `not json`} {
		if w := postProperty(srv, body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", body, w.Code)
		}
	}
	if got := cloud.propCalls(); len(got) != 2 {
		t.Errorf("invalid requests reached the cloud: %v", got)
	}

	cloud.fail = errors.New("wyze said no")
	if w := postProperty(srv, `{"property":"motion_detection","value":"off"}`); w.Code != http.StatusBadGateway {
		t.Errorf("cloud failure: status = %d, want 502", w.Code)
	}

	// Flip has no cloud command, and no go2rtc is attached.
	srv.SetGo2RTCAPI(nil)
	if w := postProperty(srv, `{"property":"hor_flip","value":"on"}`); w.Code != http.StatusServiceUnavailable {
		t.Errorf("no route: status = %d, want 503", w.Code)
	}
}

func TestHandleAPICameraAction_PropertyGoesLocal(t *testing.T) {
	// With go2rtc attached, flip goes over the camera's local session,
	// woken because it has no cloud command, and not to the cloud.
	// Motion detection goes local without the wake, then to the cloud.
	var hits []string
	var mu sync.Mutex
	g2r := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(g2r.Close)
	srv, _ := testServer(t)
	cloud := &fakeCloud{}
	srv.cloud = cloud
	srv.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(g2r.URL, zerolog.Nop()))
	injectStreamingCamera(srv, "kitchen")

	if w := postProperty(srv, `{"property":"hor_flip","value":"on"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"value":"on"`) {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if got := cloud.propCalls(); len(got) != 0 {
		t.Errorf("flip reached the cloud: %v", got)
	}
	if w := postProperty(srv, `{"property":"motion_detection","value":"on"}`); w.Code != http.StatusOK {
		t.Fatalf("motion_detection: status = %d body=%s", w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"/api/wyze/hor_flip?src=kitchen&wake=1", "/api/wyze/motion_detection?src=kitchen"}
	if !slices.Equal(hits, want) {
		t.Errorf("go2rtc hits = %v, want %v", hits, want)
	}
}

func TestHandleAPICameraAction_Reboot(t *testing.T) {
	// POST reboot sends one restart to the cloud and logs it. GET is not
	// an action (404), a cloud failure is a 502 and no cloud is a 503.
	srv, _ := testServer(t)
	cloud := &fakeCloud{}
	srv.cloud = cloud
	srv.SetMetricsSources(nil, nil, nil, NewEventLog(10))
	injectStreamingCamera(srv, "kitchen")

	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("POST", "/api/cameras/kitchen/reboot", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if len(cloud.actions) != 1 || cloud.actions[0] != "kitchen:restart" {
		t.Errorf("cloud actions = %v", cloud.actions)
	}
	if ev := srv.Events().Snapshot(); len(ev) != 1 || !strings.Contains(ev[0].Message, "reboot") {
		t.Errorf("events = %+v", ev)
	}
	w = httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("GET", "/api/cameras/kitchen/reboot", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("GET reboot: %d, want 404", w.Code)
	}
	cloud.fail = errors.New("offline")
	w = httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("POST", "/api/cameras/kitchen/reboot", nil))
	if w.Code != http.StatusBadGateway {
		t.Errorf("cloud failure: %d, want 502", w.Code)
	}
	cloud.fail = fmt.Errorf("devicemgmt restart: %w", wyzeapi.ErrNotSupported)
	w = httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("POST", "/api/cameras/kitchen/reboot", nil))
	if w.Code != http.StatusNotImplemented {
		t.Errorf("no reboot command: %d, want 501", w.Code)
	}
	srv.cloud = nil
	w = httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("POST", "/api/cameras/kitchen/reboot", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("no cloud: %d, want 503", w.Code)
	}
}

func TestRenderCamera_Controls(t *testing.T) {
	// The detail page renders the flip and night vision buttons and the
	// reboot button with the data attributes app.js uses to send them.
	srv, _ := testServer(t)
	injectStreamingCamera(srv, "kitchen")
	w := httptest.NewRecorder()
	srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/kitchen", nil))
	body := w.Body.String()
	for _, want := range []string{
		`data-property="hor_flip" data-value="on"`,
		`data-property="ver_flip" data-value="off"`,
		`data-property="night_vision" data-value="auto"`,
		`class="reboot-btn danger" data-cam="kitchen"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("detail page missing %q", want)
		}
	}
}

func TestRenderCamera_NoTUTKSettings(t *testing.T) {
	// A WebRTC camera has no flip or night vision command, so the page
	// shows only the reboot button.
	srv, _ := testServer(t)
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "door", Model: "AN_RDB1", MAC: "AABBCCDDEEFF"}, "hd", true, false)
	cam.SetState(camera.StateStreaming)
	srv.camMgr.InjectCamera("door", cam)
	w := httptest.NewRecorder()
	srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/door", nil))
	body := w.Body.String()
	if strings.Contains(body, `class="prop-btn"`) || strings.Contains(body, `id="settings-state"`) {
		t.Error("WebRTC camera page has flip or night vision controls")
	}
	if !strings.Contains(body, `class="reboot-btn danger" data-cam="door"`) {
		t.Error("WebRTC camera page has no reboot button")
	}
}

func TestRenderHEVC(t *testing.T) {
	// A Lake camera sends H.265: its player knows it, and has the substream
	// for a browser that does not play it.
	srv, _ := testServer(t)
	level, charging, used := 87, true, 50
	srv.camMgr.InjectCamera("pan", camera.NewCamera(wyzeapi.CameraInfo{Name: "pan", Model: "ME_WCO3", MAC: "AABBCCDDEEFF", Battery: &level, Charging: &charging, SDCard: "ready", SDCardUsed: &used}, "hd", true, false))
	srv.camMgr.InjectCamera("den", camera.NewCamera(wyzeapi.CameraInfo{Name: "den", Model: "WYZE_CAKP2JFUS", MAC: "AABBCCDDEE01"}, "hd", true, false))
	page := func(path string, h http.HandlerFunc) string {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest("GET", path, nil))
		return w.Body.String()
	}
	const player, plain = `<video-rtc data-hevc data-h264="/ws?src=pan_sub" src="/ws?src=pan"`, `<video-rtc data-hevc src="/ws?src=pan"`
	for _, tt := range []struct {
		codec, external, want string
	}{
		{"", "", plain},
		{"h264", "", player},
		{"h264", "http://go2rtc:1984", plain},
	} {
		srv.cfg.SubstreamCodec, srv.cfg.Go2RTCURL = tt.codec, tt.external
		for path, h := range map[string]http.HandlerFunc{"/camera/pan": srv.handleCameraPage, "/": srv.handleIndex} {
			if body := page(path, h); !strings.Contains(body, tt.want) {
				t.Errorf("codec %q, external %q: %s has no %s", tt.codec, tt.external, path, tt.want)
			}
		}
	}
	if body := page("/camera/pan", srv.handleCameraPage); !strings.Contains(body, `id="hevc-hint" hidden`) || !strings.Contains(body, "<td>87%, charging</td>") || !strings.Contains(body, "<td>ready, 50% used</td>") {
		t.Error("the page has no H.265 hint, battery level or card")
	}
	if body := page("/camera/den", srv.handleCameraPage); strings.Contains(body, "hevc") || strings.Contains(body, "Battery") || strings.Contains(body, "<td>SD card<") {
		t.Error("H.265, battery or card on the page of a V3")
	}
}

func TestRenderCamera_DeviceMgmt(t *testing.T) {
	// The siren needs SIREN_ENABLED.
	srv, _ := testServer(t)
	srv.cloud = &fakeCloud{}
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "pan", Model: "HL_PAN4", MAC: "AABBCCDDEEFF"}, "hd", true, false)
	srv.camMgr.InjectCamera("pan", cam)
	for _, siren := range []bool{false, true} {
		srv.cfg.SirenEnabled = siren
		w := httptest.NewRecorder()
		srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/pan", nil))
		body := w.Body.String()
		for want, on := range map[string]bool{
			`data-property="notifications"`: true,
			`data-property="spotlight"`:     true,
			`data-property="siren"`:         siren,
			`data-property="night_vision"`:  true,
			`data-property="irled"`:         true,
			`data-property="status_light"`:  true,
			`data-property="hor_flip"`:      false,
			`class="reboot-btn`:             true,
		} {
			if strings.Contains(body, want) != on {
				t.Errorf("siren enabled %v: page has %s = %v, want %v", siren, want, !on, on)
			}
		}
	}

	og := camera.NewCamera(wyzeapi.CameraInfo{Name: "og", Model: "GW_GC1", MAC: "AABBCCDDEE01"}, "hd", true, false)
	srv.camMgr.InjectCamera("og", og)
	w := httptest.NewRecorder()
	srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/og", nil))
	for _, not := range []string{`data-property="status_light"`, `data-property="irled"`} {
		if strings.Contains(w.Body.String(), not) {
			t.Errorf("OG page with no gwell-proxy has %s", not)
		}
	}
}

func TestRenderCamera_Spotlight(t *testing.T) {
	// The spotlight buttons render for a camera with its own light or a
	// light accessory, also over WebRTC, and not for the garage
	// controller or a camera with no light.
	srv, _ := testServer(t)
	for _, tc := range []struct {
		info wyzeapi.CameraInfo
		want bool
	}{
		{wyzeapi.CameraInfo{Name: "flood", Model: "HL_CFL2", MAC: "AABBCCDDEE10"}, true},
		{wyzeapi.CameraInfo{Name: "bulb", Model: "HL_BC", MAC: "AABBCCDDEE11"}, true},
		{wyzeapi.CameraInfo{Name: "yard", Model: "HL_CAM3P", MAC: "AABBCCDDEE12", Dongle: "HL_CFL"}, true},
		{wyzeapi.CameraInfo{Name: "garage", Model: "HL_CAM3P", MAC: "AABBCCDDEE13", Dongle: "HL_CGDC"}, false},
		{wyzeapi.CameraInfo{Name: "hall", Model: "HL_CAM4", MAC: "AABBCCDDEE14"}, true},
		{wyzeapi.CameraInfo{Name: "gate", Model: "HL_CAM4", MAC: "AABBCCDDEE15", Dongle: "HL_CGDC"}, true},
		{wyzeapi.CameraInfo{Name: "den", Model: "HL_PAN3", MAC: "AABBCCDDEE16"}, false},
	} {
		cam := camera.NewCamera(tc.info, "hd", true, false)
		cam.SetState(camera.StateStreaming)
		srv.camMgr.InjectCamera(tc.info.Name, cam)
		w := httptest.NewRecorder()
		srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/"+tc.info.Name, nil))
		got := strings.Contains(w.Body.String(), `data-property="spotlight" data-value="on"`)
		if got != tc.want {
			t.Errorf("%s (%s, dongle %q): spotlight buttons = %v, want %v", tc.info.Name, tc.info.Model, tc.info.Dongle, got, tc.want)
		}
	}
}

type nopGwell struct{}

func (nopGwell) SetNightVision(context.Context, string, int, wyzectl.NightVisionMode) error {
	return nil
}

func (nopGwell) SetSetting(context.Context, string, int, string, int) error { return nil }
func (nopGwell) QuickReply(context.Context, string, int) error              { return nil }

func TestRenderCamera_GwellNightVision(t *testing.T) {
	// A Cam Pan Duo streams over WebRTC and takes night vision through
	// gwell-proxy; flip stays TUTK only.
	srv, _ := testServer(t)
	srv.gwell = nopGwell{}
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "duo", Model: "GW_DUO", MAC: "AABBCCDDEE02"}, "hd", true, false)
	cam.SetState(camera.StateStreaming)
	srv.camMgr.InjectCamera("duo", cam)
	w := httptest.NewRecorder()
	srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/duo", nil))
	body := w.Body.String()
	if !strings.Contains(body, `data-property="night_vision" data-value="on"`) {
		t.Error("Duo page has no night vision controls")
	}
	for _, want := range []string{"night_trigger", "irled", "status_light", "motion_tagging"} {
		if !strings.Contains(body, `data-property="`+want+`"`) {
			t.Errorf("Duo page has no %s", want)
		}
	}
	if !strings.Contains(body, `data-control="night_trigger">`) {
		t.Error("the night trigger is hidden, and nothing reads it to show it")
	}
	if strings.Contains(body, `data-property="hor_flip"`) {
		t.Error("Duo page has flip controls")
	}

	srv.gwell = nil
	w = httptest.NewRecorder()
	srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/duo", nil))
	if strings.Contains(w.Body.String(), `data-property="night_vision"`) {
		t.Error("night vision shown with GWELL_ENABLED off")
	}
}
