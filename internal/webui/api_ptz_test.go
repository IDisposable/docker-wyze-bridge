package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
	"github.com/rs/zerolog"
)

type ptzCall struct{ method, path, src, body string }

// ptzServer wires a Server whose go2rtc points at a fake that records
// /api/wyze/* control calls.
func ptzServer(t *testing.T, offline bool) (*Server, *[]ptzCall) {
	t.Helper()
	srv, _ := testServer(t)
	var mu sync.Mutex
	var calls []ptzCall
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, ptzCall{r.Method, r.URL.Path, r.URL.Query().Get("src"), string(b)})
		mu.Unlock()
		if offline {
			http.Error(w, `stream "x" has no active wyze camera`, http.StatusNotFound)
			return
		}
		if r.URL.Path == "/api/wyze/ptz_state" {
			w.Write([]byte(`{"vertical":90,"horizontal":180}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(fake.Close)
	srv.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(fake.URL, zerolog.Nop()))
	return srv, &calls
}

func injectCam(srv *Server, name, model string) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: name, Model: model, MAC: "AABBCCDDEEFF", LanIP: "10.0.0.2"}, "hd", true, false)
	cam.SetState(camera.StateStreaming)
	srv.camMgr.InjectCamera(name, cam)
}

func doPTZ(srv *Server, method, cam, body string) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != "" {
		rdr = bytes.NewBufferString(body)
	}
	req := httptest.NewRequest(method, "/api/cameras/"+cam+"/ptz", rdr)
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, req)
	return w
}

func TestPTZ_MoveAndStop(t *testing.T) {
	srv, calls := ptzServer(t, false)
	injectCam(srv, "pan", "HL_PAN2")

	if w := doPTZ(srv, "POST", "pan", `{"action":"move","direction":"left","speed":7}`); w.Code != http.StatusOK {
		t.Fatalf("move: %d %s", w.Code, w.Body)
	}
	if w := doPTZ(srv, "POST", "pan", `{"action":"move","direction":"stop"}`); w.Code != http.StatusOK {
		t.Fatalf("stop: %d %s", w.Code, w.Body)
	}
	if len(*calls) != 2 {
		t.Fatalf("calls = %+v", *calls)
	}
	if c := (*calls)[0]; c.path != "/api/wyze/rotate_action" || c.src != "pan" || c.body != `{"direction":1,"Dir":1,"speed":7}` {
		t.Errorf("move call = %+v", c)
	}
	if c := (*calls)[1]; c.body != `{"direction":0,"Dir":0,"speed":5}` {
		t.Errorf("stop call = %+v", c)
	}
}

func TestPTZ_GotoHomeAndState(t *testing.T) {
	srv, calls := ptzServer(t, false)
	injectCam(srv, "pan", "HL_PAN3")

	if w := doPTZ(srv, "POST", "pan", `{"action":"goto","vertical":90,"horizontal":180}`); w.Code != http.StatusOK {
		t.Fatalf("goto: %d %s", w.Code, w.Body)
	}
	if w := doPTZ(srv, "POST", "pan", `{"action":"home"}`); w.Code != http.StatusOK {
		t.Fatalf("home: %d %s", w.Code, w.Body)
	}
	w := doPTZ(srv, "GET", "pan", "")
	if w.Code != http.StatusOK {
		t.Fatalf("state: %d %s", w.Code, w.Body)
	}
	var resp struct {
		Position struct{ Vertical, Horizontal int }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Position.Vertical != 90 || resp.Position.Horizontal != 180 {
		t.Errorf("state body = %s (%v)", w.Body, err)
	}
	paths := []string{}
	for _, c := range *calls {
		paths = append(paths, c.method+" "+c.path)
	}
	want := "POST /api/wyze/ptz_position,POST /api/wyze/reset_rotation,GET /api/wyze/ptz_state"
	if got := strings.Join(paths, ","); got != want {
		t.Errorf("calls = %s, want %s", got, want)
	}
	if !strings.Contains((*calls)[0].body, `"v":90`) || !strings.Contains((*calls)[0].body, `"h":180`) {
		t.Errorf("goto body = %s", (*calls)[0].body)
	}
}

func TestPTZ_Validation(t *testing.T) {
	srv, calls := ptzServer(t, false)
	injectCam(srv, "pan", "HL_PAN3")
	injectCam(srv, "fixed", "WYZE_CAKP2JFUS")

	cases := []struct {
		cam, body string
		code      int
	}{
		{"fixed", `{"action":"move","direction":"left"}`, http.StatusBadRequest},
		{"pan", `{"action":"move","direction":"sideways"}`, http.StatusBadRequest},
		{"pan", `{"action":"move","direction":"left","speed":0}`, http.StatusBadRequest},
		{"pan", `{"action":"goto","vertical":200,"horizontal":10}`, http.StatusBadRequest},
		{"pan", `{"action":"goto","vertical":10}`, http.StatusBadRequest},
		{"pan", `{"action":"dance"}`, http.StatusBadRequest},
		{"pan", `not json`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		if w := doPTZ(srv, "POST", tc.cam, tc.body); w.Code != tc.code {
			t.Errorf("%s %s: code = %d, want %d (%s)", tc.cam, tc.body, w.Code, tc.code, w.Body)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("invalid requests reached go2rtc: %+v", *calls)
	}
}

func TestPTZ_WebRTCPanRejected(t *testing.T) {
	srv, _ := ptzServer(t, false)
	injectCam(srv, "duo", "GW_DUO")
	if w := doPTZ(srv, "POST", "duo", `{"action":"move","direction":"left"}`); w.Code != http.StatusNotImplemented {
		t.Errorf("code = %d, want 501", w.Code)
	}
}

func TestTUTKControls_OnlyWhileStreamingOverTUTK(t *testing.T) {
	// A Gwell P2P camera and a TUTK pan promoted to WebRTC get neither
	// the controls nor the endpoints.
	srv, calls := ptzServer(t, false)
	injectCam(srv, "og", "GW_GC1")
	injectCam(srv, "promoted", "HL_PAN3")
	srv.camMgr.GetCamera("promoted").SetForceWebRTC(true)

	for _, cam := range []string{"og", "promoted"} {
		if w := doPTZ(srv, "POST", cam, `{"action":"move","direction":"left"}`); cam == "promoted" && w.Code != http.StatusNotImplemented {
			t.Errorf("%s ptz: code = %d, want 501", cam, w.Code)
		}
		req := httptest.NewRequest("POST", "/api/cameras/"+cam+"/speak", nil)
		w := httptest.NewRecorder()
		srv.handleAPICameraAction(w, req)
		if w.Code != http.StatusNotImplemented {
			t.Errorf("%s speak: code = %d, want 501", cam, w.Code)
		}
		page := httptest.NewRecorder()
		srv.handleCameraPage(page, httptest.NewRequest("GET", "/camera/"+cam, nil))
		body := page.Body.String()
		if strings.Contains(body, `class="ptz"`) || strings.Contains(body, `class="speak"`) {
			t.Errorf("%s: TUTK controls rendered", cam)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("requests reached go2rtc: %+v", *calls)
	}
}

func TestPTZ_CameraOffline(t *testing.T) {
	srv, _ := ptzServer(t, true)
	injectCam(srv, "pan", "HL_PAN3")
	if w := doPTZ(srv, "POST", "pan", `{"action":"move","direction":"up"}`); w.Code != http.StatusConflict {
		t.Errorf("code = %d, want 409 (%s)", w.Code, w.Body)
	}
}

func TestCameraPage_PTZControlsOnlyForPanCams(t *testing.T) {
	srv, _ := ptzServer(t, false)
	injectCam(srv, "pan", "HL_PAN3")
	injectCam(srv, "fixed", "WYZE_CAKP2JFUS")
	for cam, want := range map[string]bool{"pan": true, "fixed": false} {
		w := httptest.NewRecorder()
		srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/"+cam, nil))
		if got := strings.Contains(w.Body.String(), `class="ptz"`); got != want {
			t.Errorf("%s: ptz controls rendered = %v, want %v", cam, got, want)
		}
		if got := strings.Contains(w.Body.String(), `<select class="ptz-step">`); got != want {
			t.Errorf("%s: step size rendered = %v, want %v", cam, got, want)
		}
	}
}

func TestPTZ_StepReadsThenGoes(t *testing.T) {
	srv, calls := ptzServer(t, false) // fake reports v=90 h=180
	injectCam(srv, "pan", "HL_PAN2")
	if w := doPTZ(srv, "POST", "pan", `{"action":"step","direction":"left","degrees":20}`); w.Code != http.StatusOK {
		t.Fatalf("step: %d %s", w.Code, w.Body)
	}
	if len(*calls) != 2 || (*calls)[0].path != "/api/wyze/ptz_state" || (*calls)[1].path != "/api/wyze/ptz_position" {
		t.Fatalf("calls = %+v", *calls)
	}
	if b := (*calls)[1].body; !strings.Contains(b, `"h":200`) || !strings.Contains(b, `"v":90`) {
		t.Errorf("goto body = %s, want v=90 h=200", b)
	}
	for _, body := range []string{`{"action":"step","direction":"stop"}`, `{"action":"step","direction":"up","degrees":0}`} {
		if w := doPTZ(srv, "POST", "pan", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: code = %d, want 400", body, w.Code)
		}
	}
}

// The motor directions of a Pan v3 are the ones of a camera that hangs
// upside down.
func TestPTZ_PanV3FollowsThePicture(t *testing.T) {
	srv, calls := ptzServer(t, false)
	injectCam(srv, "pan", "HL_PAN3")
	body := func(path string) string {
		for _, c := range slices.Backward(*calls) {
			if c.path == path {
				return c.body
			}
		}
		return ""
	}
	if w := doPTZ(srv, "POST", "pan", `{"action":"move","direction":"left"}`); w.Code != http.StatusOK {
		t.Fatalf("move: %d %s", w.Code, w.Body)
	}
	if b := body("/api/wyze/rotate_action"); !strings.Contains(b, `"direction":2`) {
		t.Errorf("move body = %s, want direction 2", b)
	}
	if w := doPTZ(srv, "POST", "pan", `{"action":"step","direction":"left","degrees":20}`); w.Code != http.StatusOK {
		t.Fatalf("step: %d %s", w.Code, w.Body)
	}
	if b := body("/api/wyze/ptz_position"); !strings.Contains(b, `"h":160`) {
		t.Errorf("step body = %s, want h=160", b)
	}
}

func TestStepPosition_Clamps(t *testing.T) {
	cases := []struct {
		pos wyzectl.PTZPosition
		dir wyzectl.RotationDirection
		deg int
		wv  uint8
		wh  uint16
	}{
		{wyzectl.PTZPosition{Vertical: 90, Horizontal: 180}, wyzectl.RotationLeft, 15, 90, 195},
		{wyzectl.PTZPosition{Vertical: 90, Horizontal: 180}, wyzectl.RotationRight, 15, 90, 165},
		{wyzectl.PTZPosition{Vertical: 90, Horizontal: 180}, wyzectl.RotationUp, 15, 75, 180},
		{wyzectl.PTZPosition{Vertical: 90, Horizontal: 180}, wyzectl.RotationDown, 15, 105, 180},
		{wyzectl.PTZPosition{Vertical: 5, Horizontal: 350}, wyzectl.RotationUp, 15, 0, 350},
		{wyzectl.PTZPosition{Vertical: 175, Horizontal: 350}, wyzectl.RotationDown, 15, 180, 350},
		{wyzectl.PTZPosition{Vertical: 90, Horizontal: 350}, wyzectl.RotationLeft, 15, 90, 359},
		{wyzectl.PTZPosition{Vertical: 90, Horizontal: 5}, wyzectl.RotationRight, 15, 90, 0},
	}
	for _, tc := range cases {
		v, h := stepPosition(tc.pos, tc.dir, tc.deg)
		if v != tc.wv || h != tc.wh {
			t.Errorf("stepPosition(%+v, %d, %d) = %d,%d want %d,%d", tc.pos, tc.dir, tc.deg, v, h, tc.wv, tc.wh)
		}
	}
}

type moveGwell struct {
	nopGwell
	calls []string
	err   error
}

func (g *moveGwell) RotateByAction(_ context.Context, mac string, dir wyzectl.RotationDirection, _ uint8) error {
	g.calls = append(g.calls, fmt.Sprintf("%s move %d", mac, dir))
	return g.err
}

func (g *moveGwell) Step(_ context.Context, mac string, dir wyzectl.RotationDirection, deg int) error {
	g.calls = append(g.calls, fmt.Sprintf("%s step %d %d", mac, dir, deg))
	return g.err
}

func (g *moveGwell) GoToPoint(_ context.Context, mac string, info wyzeapi.CameraInfo, n int) error {
	if n > 4 {
		return wyzeapi.ErrNoWaypoint
	}
	g.calls = append(g.calls, fmt.Sprintf("%s %s point %d", mac, info.Model, n))
	return g.err
}

func (g *moveGwell) Home(_ context.Context, mac string, info wyzeapi.CameraInfo) error {
	g.calls = append(g.calls, fmt.Sprintf("%s %s home", mac, info.Model))
	return g.err
}

func TestPTZ_Gwell(t *testing.T) {
	srv, tutk := ptzServer(t, false)
	g := &moveGwell{}
	srv.gwell = g
	srv.cloud = &fakeCloud{}
	injectCam(srv, "lite", "GW_PANOG")
	injectCam(srv, "duo", "GW_DUO")
	injectCam(srv, "og", "GW_GC1")
	injectCam(srv, "promoted", "GW_DUO")
	srv.camMgr.GetCamera("promoted").SetForceWebRTC(true)

	for _, tc := range []struct {
		cam, body string
		code      int
	}{
		{"lite", `{"action":"move","direction":"left","speed":9}`, 200},
		{"lite", `{"action":"move","direction":"stop"}`, 200},
		{"duo", `{"action":"step","direction":"up"}`, 200},
		{"duo", `{"action":"step","direction":"up","degrees":91}`, 400},
		{"duo", `{"action":"point","point":1}`, 200},
		{"duo", `{"action":"point","point":5}`, 404},
		{"lite", `{"action":"home"}`, 200},
		{"lite", `{"action":"cruise","on":true}`, 200},
		{"lite", `{"action":"cruise"}`, 400},
		{"duo", `{"action":"cruise","on":true}`, 501},
		{"og", `{"action":"move","direction":"left"}`, 400},
		{"promoted", `{"action":"move","direction":"left"}`, 501},
	} {
		if w := doPTZ(srv, "POST", tc.cam, tc.body); w.Code != tc.code {
			t.Errorf("%s %s: %d %s, want %d", tc.cam, tc.body, w.Code, w.Body, tc.code)
		}
	}
	want := []string{"AABBCCDDEEFF move 1", "AABBCCDDEEFF move 0", "AABBCCDDEEFF step 3 15",
		"AABBCCDDEEFF GW_DUO point 1", "AABBCCDDEEFF GW_PANOG home"}
	if !slices.Equal(g.calls, want) || len(*tutk) != 0 {
		t.Errorf("gwell %v, want %v; go2rtc %v", g.calls, want, *tutk)
	}
	if w := doPTZ(srv, "GET", "duo", ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("position: %d, want 405", w.Code)
	}
	g.err = wyzectl.ErrCameraOffline
	if w := doPTZ(srv, "POST", "duo", `{"action":"move","direction":"left"}`); w.Code != http.StatusConflict {
		t.Errorf("no stream: %d, want 409", w.Code)
	}

	for cam, pad := range map[string]bool{"lite": true, "duo": true, "og": false, "promoted": false} {
		w := httptest.NewRecorder()
		srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/"+cam, nil))
		body := w.Body.String()
		if got := strings.Contains(body, `class="ptz"`); got != pad {
			t.Errorf("%s: pad %v, want %v", cam, got, pad)
		}
		for _, button := range []string{`"action":"point"`, "data-ptz-home"} {
			if got := strings.Contains(body, button); got != pad {
				t.Errorf("%s: %s %v, want %v", cam, button, got, pad)
			}
		}
	}
}
