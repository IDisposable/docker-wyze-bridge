package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/issues"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// injectStreamingCamera registers a TUTK camera in StateStreaming so
// /api/cameras/<name>/* action handlers find a real target.
func injectStreamingCamera(srv *Server, name string) *camera.Camera {
	cam := camera.NewCamera(wyzeapi.CameraInfo{
		Name:  name,
		Model: "WYZE_CAKP2JFUS",
		MAC:   "AABBCC" + strings.ToUpper(name[:1]) + "11223344",
		LanIP: "10.0.0.1",
	}, "hd", true, false)
	cam.SetState(camera.StateStreaming)
	srv.camMgr.InjectCamera(name, cam)
	return cam
}

func TestHandleAPICameraAction_AudioToggle(t *testing.T) {
	srv, _ := testServer(t)
	cam := injectStreamingCamera(srv, "kitchen")
	cam.SetAudioOn(true)

	body := bytes.NewBufferString(`{"enabled":false}`)
	req := httptest.NewRequest("POST", "/api/cameras/kitchen/audio", body)
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
	}
	if cam.GetAudioOn() {
		t.Error("AudioOn not flipped to false")
	}
	var resp map[string]any
	_ = json.NewDecoder(w.Body).Decode(&resp)
	if resp["audio"] != false {
		t.Errorf("response audio = %v, want false", resp["audio"])
	}
}

func TestHandleAPICameraAction_QualityValidation(t *testing.T) {
	srv, _ := testServer(t)
	injectStreamingCamera(srv, "garage")

	cases := []struct {
		body     string
		wantCode int
	}{
		{`{"quality":"4k"}`, http.StatusBadRequest}, // invalid value
		{`not json`, http.StatusBadRequest},         // malformed
		{`{"quality":"hd"}`, http.StatusOK},         // valid; testServer's mock go2rtc accepts the AddStream
	}
	for _, c := range cases {
		req := httptest.NewRequest("POST", "/api/cameras/garage/quality", bytes.NewBufferString(c.body))
		w := httptest.NewRecorder()
		srv.handleAPICameraAction(w, req)
		if w.Code != c.wantCode {
			t.Errorf("body %q: status = %d, want %d (body=%s)", c.body, w.Code, c.wantCode, w.Body.String())
		}
		// All error responses should be JSON, not bare text.
		if c.wantCode >= 400 {
			if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Errorf("body %q: error content-type = %q, want json", c.body, ct)
			}
		}
	}
}

// fakeRecordingController satisfies recordingController without spawning ffmpeg.
type fakeRecordingController struct {
	started  atomic.Int32
	stopped  atomic.Int32
	startErr error
}

func (f *fakeRecordingController) Start(_ context.Context, _ string) error {
	f.started.Add(1)
	return f.startErr
}
func (f *fakeRecordingController) Stop(_ string) {
	f.stopped.Add(1)
}

// fakeRecObserver satisfies the RecordingObserver interface; needed
// because recMgr is type-asserted to recordingController inside the
// handler and the underlying value must also be the controller.
type fakeRecMgr struct {
	*fakeRecordingController
	recording bool
}

func (f *fakeRecMgr) IsRecording(_ string) bool   { return f.recording }
func (f *fakeRecMgr) ActiveRecorders() []string   { return nil }
func (f *fakeRecMgr) SessionBytes(_ string) int64 { return 0 }

func TestHandleAPICameraAction_RecordStartStop(t *testing.T) {
	srv, _ := testServer(t)
	injectStreamingCamera(srv, "deck")
	ctrl := &fakeRecordingController{}
	srv.recMgr = &fakeRecMgr{fakeRecordingController: ctrl}

	// Start
	req := httptest.NewRequest("POST", "/api/cameras/deck/record", bytes.NewBufferString(`{"action":"start"}`))
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("start status %d: %s", w.Code, w.Body.String())
	}
	if ctrl.started.Load() != 1 {
		t.Errorf("Start not invoked, count = %d", ctrl.started.Load())
	}

	// Stop
	req = httptest.NewRequest("POST", "/api/cameras/deck/record", bytes.NewBufferString(`{"action":"stop"}`))
	w = httptest.NewRecorder()
	srv.handleAPICameraAction(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("stop status %d", w.Code)
	}
	if ctrl.stopped.Load() != 1 {
		t.Errorf("Stop not invoked, count = %d", ctrl.stopped.Load())
	}
}

func TestHandleAPIDiscover(t *testing.T) {
	srv, _ := testServer(t)

	// No hook wired -> 503
	req := httptest.NewRequest("POST", "/api/discover", nil)
	w := httptest.NewRecorder()
	srv.handleAPIDiscover(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("no-hook status = %d, want 503", w.Code)
	}

	// GET -> 405
	req = httptest.NewRequest("GET", "/api/discover", nil)
	w = httptest.NewRecorder()
	srv.handleAPIDiscover(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", w.Code)
	}

	// Hook wired -> 200, hook fires
	var hit atomic.Int32
	srv.OnDiscoverRequest(func(context.Context) { hit.Add(1) })
	req = httptest.NewRequest("POST", "/api/discover", nil)
	w = httptest.NewRecorder()
	srv.handleAPIDiscover(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("with-hook status = %d", w.Code)
	}
	// The hook fires in a goroutine; poll briefly so the assert isn't flaky.
	for range 100 {
		if hit.Load() > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if hit.Load() == 0 {
		t.Error("discover callback didn't fire within 100ms")
	}
}

func TestHandleHealth_DegradedWhenIssuesOpen(t *testing.T) {
	srv, _ := testServer(t)
	srv.issues = issues.New()
	srv.issues.Report(issues.Issue{
		ID:       "test/issue",
		Severity: issues.SeverityError,
		Scope:    "config",
		Message:  "synthetic problem",
	})

	req := httptest.NewRequest("GET", "/api/health", nil)
	w := httptest.NewRecorder()
	srv.handleHealth(w, req)

	var body map[string]any
	_ = json.NewDecoder(w.Body).Decode(&body)
	if body["status"] != "degraded" {
		t.Errorf("status = %v, want degraded", body["status"])
	}
	if body["config_errors"] != float64(1) { // JSON numbers decode as float64
		t.Errorf("config_errors = %v, want 1", body["config_errors"])
	}
	list, ok := body["issues"].([]any)
	if !ok || len(list) != 1 {
		t.Errorf("issues list shape wrong: %v", body["issues"])
	}
}

// fakeKVSProvider satisfies KVSStreamProvider with a canned response
// matching what wyzeapi.GetCameraKVSConfig produces.
type fakeKVSProvider struct {
	signalingURL string
	ice          []KVSIceServer
	authToken    string
	err          error
}

func (f *fakeKVSProvider) GetCameraStream(_ context.Context, cam wyzeapi.CameraInfo) (string, []KVSIceServer, string, error) {
	return f.signalingURL, f.ice, f.authToken, f.err
}

func TestHandleShimKVSSignaling_HappyPath(t *testing.T) {
	srv, _ := testServer(t)
	cam := camera.NewCamera(wyzeapi.CameraInfo{
		Name:  "front_door",
		Model: "AN_RDB1", // WebRTC streamer
		MAC:   "BEBEBEBEBEBE",
	}, "hd", true, false)
	srv.camMgr.InjectCamera("front_door", cam)
	srv.kvs = &fakeKVSProvider{
		signalingURL: "wss://wyze-mars-webcsrv.wyzecam.com?token=xyz",
		ice: []KVSIceServer{
			{URL: "stun:stun.kinesisvideo.us-west-2.amazonaws.com:443"},
			{URL: "turn:turn.example.com:443", Username: "u", Credential: "p"},
		},
		authToken: "auth-blob",
	}

	req := httptest.NewRequest("GET", "/internal/wyze/webrtc/front_door", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	w := httptest.NewRecorder()
	srv.handleShimKVSSignaling(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
	}
	var got map[string]any
	_ = json.NewDecoder(w.Body).Decode(&got)
	if got["signalingUrl"] != "wss://wyze-mars-webcsrv.wyzecam.com?token=xyz" {
		t.Errorf("signalingUrl = %v", got["signalingUrl"])
	}
	if got["result"] != "ok" {
		t.Errorf("result = %v", got["result"])
	}
	servers, _ := got["servers"].([]any)
	if len(servers) != 2 {
		t.Fatalf("servers count = %d, want 2", len(servers))
	}
	first, _ := servers[0].(map[string]any)
	if first["urls"] != "stun:stun.kinesisvideo.us-west-2.amazonaws.com:443" {
		t.Errorf("ice urls = %v", first["urls"])
	}
	if _, ok := first["url"]; ok {
		t.Errorf("ice server used url key: %v", first)
	}
	second, _ := servers[1].(map[string]any)
	if second["username"] != "u" || second["credential"] != "p" {
		t.Errorf("turn auth = %v", second)
	}
	// go2rtc only reads "urls"; anything else leaves pion with no STUN/TURN (#150)
	for i, s := range servers {
		m, _ := s.(map[string]any)
		if _, ok := m["urls"].(string); !ok {
			t.Errorf("servers[%d] has no \"urls\": %v", i, m)
		}
	}
}

func TestHandleShimKVSSignaling_ServesTUTKCamera(t *testing.T) {
	// A camera the bridge streams over TUTK or Gwell P2P still gets
	// signaling, so a temporary go2rtc stream can try WebRTC on it.
	for _, model := range []string{"HL_CAM4", "GW_GC1"} {
		t.Run(model, func(t *testing.T) {
			srv, _ := testServer(t)
			cam := camera.NewCamera(wyzeapi.CameraInfo{
				Name: "front_door", Model: model, MAC: "AABB",
			}, "hd", true, false)
			srv.camMgr.InjectCamera("front_door", cam)
			srv.kvs = &fakeKVSProvider{signalingURL: "wss://wyze-mars-webcsrv.wyzecam.com?token=tutk"}

			w := httptest.NewRecorder()
			srv.handleShimKVSSignaling(w, newShimReq("GET", "/internal/wyze/webrtc/front_door"))

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestHandleShimKVSSignaling_ErrorsAreJSON(t *testing.T) {
	// go2rtc decodes the body before the status, so a plain-text error
	// shows up as "invalid character" and hides the reason.
	srv, _ := testServer(t)
	srv.camMgr.InjectCamera("no_mac", camera.NewCamera(wyzeapi.CameraInfo{Name: "no_mac", Model: "HL_CAM4"}, "hd", true, false))
	srv.kvs = &fakeKVSProvider{}

	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/internal/wyze/webrtc/missing", http.StatusNotFound},
		{"/internal/wyze/webrtc/no_mac", http.StatusNotFound},
		{"/internal/wyze/webrtc/", http.StatusBadRequest},
	} {
		w := httptest.NewRecorder()
		srv.handleShimKVSSignaling(w, newShimReq("GET", tc.path))
		if w.Code != tc.status {
			t.Errorf("%s: status = %d, want %d", tc.path, w.Code, tc.status)
		}
		var got map[string]string
		if err := json.NewDecoder(w.Body).Decode(&got); err != nil || got["result"] == "" || got["result"] == "ok" {
			t.Errorf("%s: body not a JSON error: %v %v", tc.path, got, err)
		}
	}
}

func TestHandleShimKVSSignaling_ForceWebRTCPassesGate(t *testing.T) {
	// The runtime TUTK→WebRTC auto-fallback flips a per-Camera flag
	// without changing the model registry. The shim must honor it so
	// a promoted HL_CAM4 (or any other TUTK-default model) can
	// actually mint a KVS signaling URL.
	srv, _ := testServer(t)
	cam := camera.NewCamera(wyzeapi.CameraInfo{
		Name: "front_door", Model: "HL_CAM4", MAC: "AABB",
	}, "hd", true, false)
	cam.SetForceWebRTC(true)
	srv.camMgr.InjectCamera("front_door", cam)
	srv.kvs = &fakeKVSProvider{
		signalingURL: "wss://wyze-mars-webcsrv.wyzecam.com?token=forced",
		ice:          []KVSIceServer{{URL: "stun:stun.example.com:443"}},
	}

	req := httptest.NewRequest("GET", "/internal/wyze/webrtc/front_door", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	w := httptest.NewRecorder()
	srv.handleShimKVSSignaling(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s; force-promoted camera should reach KVS", w.Code, w.Body.String())
	}
}
