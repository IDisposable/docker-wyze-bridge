package camera

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// mockGo2RTCServer creates a fake go2rtc API for testing.
func mockGo2RTCServer(t *testing.T) (*httptest.Server, *go2rtcmgr.APIClient) {
	t.Helper()
	streams := make(map[string]bool) // track added streams

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/streams" && r.Method == "GET":
			result := make(map[string]*go2rtcmgr.StreamInfo)
			for name := range streams {
				result[name] = &go2rtcmgr.StreamInfo{
					Producers: []go2rtcmgr.ProducerInfo{{URL: "wyze://test"}},
				}
			}
			json.NewEncoder(w).Encode(result)
		case r.URL.Path == "/api/streams" && r.Method == "PUT":
			name := r.URL.Query().Get("name")
			if name != "" {
				streams[name] = true
			}
			w.WriteHeader(200)
		case r.URL.Path == "/api/streams" && r.Method == "DELETE":
			name := r.URL.Query().Get("src") // go2rtc deletes by src=, not name=
			delete(streams, name)
			w.WriteHeader(200)
		case r.URL.Path == "/api/frame.jpeg":
			w.Write([]byte{0xFF, 0xD8})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)

	api := go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop())
	return srv, api
}

func mockWyzeAPIServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"code": "1",
			"data": map[string]any{
				"device_list": []any{
					map[string]any{
						"product_type":  "Camera",
						"product_model": "HL_CAM4",
						"mac":           "AABB01",
						"nickname":      "Front Door",
						"enr":           "enr1",
						"firmware_ver":  "4.52.9",
						"device_params": map[string]any{
							"p2p_id":            "UID01234567890123456",
							"power_switch":      float64(1),
							"p2p_type":          float64(4),
							"ip":                "10.0.0.1",
							"dtls":              float64(1),
							"camera_thumbnails": map[string]any{},
						},
					},
					map[string]any{
						"product_type":  "Camera",
						"product_model": "WYZE_CAKP2JFUS",
						"mac":           "AABB02",
						"nickname":      "Backyard",
						"enr":           "enr2",
						"firmware_ver":  "4.36.14",
						"device_params": map[string]any{
							"p2p_id":            "UID01234567890123457",
							"p2p_type":          float64(4),
							"ip":                "10.0.0.2",
							"dtls":              float64(1),
							"camera_thumbnails": map[string]any{},
						},
					},
				},
			},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTestManager(t *testing.T) (*Manager, *go2rtcmgr.APIClient) {
	t.Helper()

	_, go2rtcAPI := mockGo2RTCServer(t)

	cfg := &config.Config{
		Quality:         "hd",
		Audio:           true,
		CamOverrides:    make(map[string]config.CamOverride),
		RefreshInterval: 30 * time.Minute,
	}

	wapi := wyzeapi.NewClient(wyzeapi.Credentials{}, "test", zerolog.Nop())
	mgr := NewManager(cfg, wapi, go2rtcAPI, zerolog.Nop())
	return mgr, go2rtcAPI
}

func TestManager_ConnectAll_Empty(t *testing.T) {
	mgr, _ := newTestManager(t)
	ctx := context.Background()

	// No cameras → nothing happens, no panic
	mgr.ConnectAll(ctx)
}

func TestManager_ConnectCamera(t *testing.T) {
	mgr, go2rtcAPI := newTestManager(t)
	ctx := context.Background()

	cam := NewCamera(wyzeapi.CameraInfo{
		Name:  "test_cam",
		LanIP: "10.0.0.1",
		P2PID: "UID12345678901234567",
		ENR:   "enr123",
		MAC:   "AABB01",
		Model: "HL_CAM4",
		DTLS:  true,
	}, "hd", true, false)

	mgr.cameras["test_cam"] = cam

	mgr.connectCamera(ctx, cam)

	if cam.GetState() != StateStreaming {
		t.Errorf("state = %v, want Streaming", cam.GetState())
	}

	// Verify stream was added to go2rtc
	active, err := go2rtcAPI.HasActiveProducer(ctx, "test_cam")
	if err != nil {
		t.Fatal(err)
	}
	if !active {
		t.Error("test_cam should have an active producer")
	}
}

func TestManager_HealthCheck(t *testing.T) {
	mgr, _ := newTestManager(t)
	ctx := context.Background()

	// Camera the manager thinks is streaming but that go2rtc has no
	// entry for. HealthCheck should flip it to Error so the 10s
	// reconnect ticker picks it up (issue #100 fix — StateOffline
	// wasn't in reconnectErrored's filter).
	cam := NewCamera(wyzeapi.CameraInfo{Name: "ghost_cam"}, "hd", true, false)
	cam.SetState(StateStreaming)
	mgr.cameras["ghost_cam"] = cam

	var transitions []State
	mgr.OnStateChange(func(c *Camera, old, new State) {
		transitions = append(transitions, new)
	})

	mgr.HealthCheck(ctx)

	if cam.GetState() != StateError {
		t.Errorf("ghost cam should be Error (so reconnectErrored picks it up), got %v", cam.GetState())
	}
	if cam.GetErrorCount() != 1 {
		t.Errorf("error count should be 1, got %d", cam.GetErrorCount())
	}
	if len(transitions) != 1 || transitions[0] != StateError {
		t.Errorf("expected 1 Error state-change hook, got %v", transitions)
	}
}

func TestManager_SetQuality(t *testing.T) {
	mgr, _ := newTestManager(t)
	ctx := context.Background()

	cam := NewCamera(wyzeapi.CameraInfo{
		Name:  "qual_cam",
		LanIP: "10.0.0.1",
		P2PID: "UID12345",
		ENR:   "enr",
		MAC:   "AABB",
		Model: "HL_CAM4",
		DTLS:  true,
	}, "hd", true, false)
	mgr.cameras["qual_cam"] = cam

	_, err := mgr.SetQuality(ctx, "qual_cam", "sd")
	if err != nil {
		t.Fatalf("SetQuality: %v", err)
	}

	if cam.Quality != "sd" {
		t.Errorf("quality = %q, want sd", cam.Quality)
	}
}

func TestManager_RestartStream(t *testing.T) {
	mgr, _ := newTestManager(t)
	ctx := context.Background()

	cam := NewCamera(wyzeapi.CameraInfo{
		Name:  "restart_cam",
		LanIP: "10.0.0.1",
		P2PID: "UID12345",
		ENR:   "enr",
		MAC:   "AABB",
		Model: "HL_CAM4",
		DTLS:  true,
	}, "hd", true, false)
	cam.SetState(StateStreaming)
	mgr.cameras["restart_cam"] = cam

	var stateChanges []State
	mgr.OnStateChange(func(c *Camera, old, new State) {
		stateChanges = append(stateChanges, new)
	})

	mgr.RestartStream(ctx, "restart_cam")

	// Should have gone offline then reconnected
	if len(stateChanges) < 2 {
		t.Fatalf("expected at least 2 state changes, got %d: %v", len(stateChanges), stateChanges)
	}
	if stateChanges[0] != StateOffline {
		t.Errorf("first transition should be Offline, got %v", stateChanges[0])
	}
}

func TestManager_RestartStream_UsesPUTAndNotifiesOnStreamRestart(t *testing.T) {
	// RestartStream must replace the go2rtc stream via PUT (never
	// calling DELETE, which races go2rtc's unlocked stream map) and
	// fire OnStreamRestart so open player sockets reconnect promptly.
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	cfg := &config.Config{Quality: "hd", Audio: true, CamOverrides: map[string]config.CamOverride{}, RefreshInterval: time.Hour}
	mgr := NewManager(cfg, wyzeapi.NewClient(wyzeapi.Credentials{}, "test", zerolog.Nop()), go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop()), zerolog.Nop())

	cam := NewCamera(wyzeapi.CameraInfo{
		Name:  "restart_cam",
		LanIP: "10.0.0.1",
		P2PID: "UID12345",
		ENR:   "enr",
		MAC:   "AABB",
		Model: "HL_CAM4",
		DTLS:  true,
	}, "hd", true, false)
	cam.SetState(StateStreaming)
	mgr.cameras[cam.Name()] = cam

	var restarted []string
	mgr.OnStreamRestart(func(c *Camera, reason string) {
		restarted = append(restarted, c.Name()+":"+reason)
	})

	mgr.RestartStream(context.Background(), "restart_cam")

	if len(methods) != 1 || methods[0] != http.MethodPut {
		t.Errorf("go2rtc HTTP methods = %v, want [PUT]", methods)
	}
	if len(restarted) != 1 || restarted[0] != "restart_cam:manual restart" {
		t.Errorf("OnStreamRestart calls = %v, want [restart_cam:manual restart]", restarted)
	}
}

func TestManager_RestartStream_FailedPUTDoesNotNotifyOnStreamRestart(t *testing.T) {
	// If go2rtc rejects the PUT, the camera moves to StateError and
	// OnStreamRestart must not fire (and DELETE must never be called).
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	cfg := &config.Config{Quality: "hd", Audio: true, CamOverrides: map[string]config.CamOverride{}, RefreshInterval: time.Hour}
	mgr := NewManager(cfg, wyzeapi.NewClient(wyzeapi.Credentials{}, "test", zerolog.Nop()), go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop()), zerolog.Nop())

	cam := NewCamera(wyzeapi.CameraInfo{
		Name:  "restart_cam",
		LanIP: "10.0.0.1",
		P2PID: "UID12345",
		ENR:   "enr",
		MAC:   "AABB",
		Model: "HL_CAM4",
		DTLS:  true,
	}, "hd", true, false)
	cam.SetState(StateStreaming)
	mgr.cameras[cam.Name()] = cam

	called := false
	mgr.OnStreamRestart(func(c *Camera, reason string) { called = true })

	mgr.RestartStream(context.Background(), "restart_cam")

	if cam.GetState() != StateError {
		t.Errorf("state after failed PUT = %v, want StateError", cam.GetState())
	}
	if len(methods) != 1 || methods[0] != http.MethodPut {
		t.Errorf("go2rtc HTTP methods = %v, want [PUT]", methods)
	}
	if called {
		t.Error("OnStreamRestart fired even though PUT failed")
	}
}

func TestManager_RestartStream_NonExistent(t *testing.T) {
	mgr, _ := newTestManager(t)
	// Should not panic
	mgr.RestartStream(context.Background(), "nonexistent")
}

func TestManager_SetQuality_NonExistent(t *testing.T) {
	mgr, _ := newTestManager(t)
	_, err := mgr.SetQuality(context.Background(), "nonexistent", "sd")
	if err != nil {
		t.Errorf("SetQuality on nonexistent should return nil, got %v", err)
	}
}

func TestManager_ReapRenameOrphans(t *testing.T) {
	// When Wyze user renames "Front Door" → "Front Gate", the next
	// Discover cycle adds a fresh "front_gate" entry — but the old
	// "front_door" entry sits forever with its stale go2rtc stream.
	// reapRenameOrphans matches on MAC and drops the orphan. Issue #100.
	mgr, go2rtcAPI := newTestManager(t)
	ctx := context.Background()

	oldCam := NewCamera(wyzeapi.CameraInfo{
		Name: "front_door", Nickname: "Front Door", MAC: "AABB01", Model: "HL_CAM4",
	}, "hd", true, false)
	oldCam.SetState(StateStreaming)
	mgr.cameras["front_door"] = oldCam

	untouched := NewCamera(wyzeapi.CameraInfo{
		Name: "backyard", Nickname: "Backyard", MAC: "AABB02", Model: "WYZE_CAKP2JFUS",
	}, "hd", true, false)
	untouched.SetState(StateStreaming)
	mgr.cameras["backyard"] = untouched

	// Pre-register the old go2rtc stream so we can assert it's deleted.
	if err := go2rtcAPI.AddStream(ctx, "front_door", "wyze://old"); err != nil {
		t.Fatalf("seed old stream: %v", err)
	}

	// Discovery now returns the renamed camera + the untouched one.
	discovered := []wyzeapi.CameraInfo{
		{Nickname: "Front Gate", MAC: "AABB01", Model: "HL_CAM4"},
		{Nickname: "Backyard", MAC: "AABB02", Model: "WYZE_CAKP2JFUS"},
	}

	mgr.mu.Lock()
	renamed := mgr.reapRenameOrphans(discovered)
	mgr.mu.Unlock()
	for _, cam := range renamed {
		mgr.removeStreams(ctx, go2rtcAPI, cam)
	}

	if _, still := mgr.cameras["front_door"]; still {
		t.Error("front_door orphan should have been reaped")
	}
	if _, still := mgr.cameras["backyard"]; !still {
		t.Error("backyard should NOT have been touched (same name, same MAC)")
	}
	streams, _ := go2rtcAPI.ListStreams(ctx)
	if _, still := streams["front_door"]; still {
		t.Error("stale go2rtc stream 'front_door' should have been deleted")
	}
}

func TestManager_ReconnectErrored(t *testing.T) {
	mgr, _ := newTestManager(t)
	ctx := context.Background()

	cam := NewCamera(wyzeapi.CameraInfo{
		Name:  "err_cam",
		LanIP: "10.0.0.1",
		P2PID: "UID12345",
		ENR:   "enr",
		MAC:   "AA",
		Model: "HL_CAM4",
		DTLS:  true,
	}, "hd", true, false)
	cam.SetState(StateError)
	cam.ErrorCount = 1
	cam.LastSeen = time.Now().Add(-1 * time.Hour) // long past backoff
	mgr.cameras["err_cam"] = cam

	mgr.reconnectErrored(ctx)

	// Should have attempted reconnect (state changed from Error)
	if cam.GetState() == StateError {
		t.Error("camera should have been reconnected from error state")
	}
}
