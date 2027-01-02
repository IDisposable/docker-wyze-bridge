package camera

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/lanresolve"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestRegisterStream_LastChangeWins(t *testing.T) {
	// Audio and quality changes that overlap each re-register the
	// camera. The PUTs go out in order, so go2rtc ends with the URL for
	// the camera's final state.
	r := &scriptedResolver{result: lanresolve.Result{Verified: true, Source: "cloud"}, checkOK: true}
	mgr, _ := newLanIPTestManager(t, r)
	cam := streamingV3(t, mgr, "pet_cam", "192.168.4.140")
	rec, client := newStreamRecorder(t)
	mgr.SetGo2RTCAPI(client)

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = mgr.SetAudio(context.Background(), "pet_cam", i%2 == 0)
		}()
		go func() {
			defer wg.Done()
			q := "hd"
			if i%2 == 0 {
				q = "sd"
			}
			_, _ = mgr.SetQuality(context.Background(), "pet_cam", q)
		}()
	}
	wg.Wait()

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if got, want := rec.put["pet_cam"], cam.StreamURL()+stallParam; got != want {
		t.Errorf("go2rtc has %q, want %q", got, want)
	}
}

func TestReplaceStream_DisconnectsEveryViewer(t *testing.T) {
	// An audio or quality change must also reach the viewers of the
	// substream. A plain register must leave all viewers alone.
	r := &scriptedResolver{result: lanresolve.Result{Verified: true, Source: "cloud"}, checkOK: true}
	mgr, _ := newLanIPTestManager(t, r)
	mgr.cfg.SubstreamWidth = 1280
	cam := streamingV3(t, mgr, "pet_cam", "192.168.4.140")
	cam.SetAudioOn(true)
	rec, client := newStreamRecorder(t)
	mgr.SetGo2RTCAPI(client)
	deleted := func() []string {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		out := rec.deleted
		rec.deleted = nil
		return out
	}

	mgr.registerStream(context.Background(), client, cam)
	if d := deleted(); len(d) != 0 {
		t.Errorf("register deleted %v", d)
	}

	want := []string{"pet_cam", "pet_cam_sub"}
	_ = mgr.SetAudio(context.Background(), "pet_cam", false)
	if d := deleted(); !slices.Equal(d, want) {
		t.Errorf("audio change deleted %v, want %v", d, want)
	}
	if _, err := mgr.SetQuality(context.Background(), "pet_cam", "sd"); err != nil {
		t.Fatal(err)
	}
	if d := deleted(); !slices.Equal(d, want) {
		t.Errorf("quality change deleted %v, want %v", d, want)
	}
}

func TestRemoveStreams_StopsLaterRegisters(t *testing.T) {
	rec, client := newStreamRecorder(t)
	mgr, _ := newTestManager(t)
	cam := NewCamera(wyzeapi.CameraInfo{Name: "gone", Model: "HL_CAM4", MAC: "80482CAE6501", LanIP: "192.0.2.20"}, "hd", true, false)
	mgr.cameras["gone"] = cam

	mgr.removeStreams(context.Background(), client, cam)
	mgr.registerStream(context.Background(), client, cam)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if _, ok := rec.put["gone"]; ok {
		t.Error("registerStream put a removed camera back")
	}
}

func TestDiscover_NoGo2RTCCallUnderManagerLock(t *testing.T) {
	// go2rtc deletes for a renamed camera run after Discover drops
	// m.mu: a go2rtc call that waits on the manager must not hang.
	var mgr *Manager
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			done := make(chan struct{})
			go func() { mgr.Cameras(); close(done) }()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Error("go2rtc DELETE ran with the manager lock held")
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	wyzeSrv := mockWyzeAPIServer(t)
	cfg := &config.Config{Quality: "hd", Audio: true, CamOverrides: map[string]config.CamOverride{}, RefreshInterval: time.Hour}
	wapi := wyzeapi.NewClient(wyzeapi.Credentials{}, "test", zerolog.Nop())
	wapi.SetAuth(&wyzeapi.AuthState{AccessToken: "tok", RefreshToken: "r", ExpiresAt: time.Now().Add(24 * time.Hour)})
	wapi.WyzeURL = wyzeSrv.URL
	mgr = NewManager(cfg, wapi, go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop()), zerolog.Nop())
	mgr.cameras["yard"] = NewCamera(wyzeapi.CameraInfo{Name: "yard", Nickname: "Yard", MAC: "AABB02"}, "hd", true, false)

	if err := mgr.Discover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if mgr.GetCamera("yard") != nil {
		t.Error("renamed camera still in the registry")
	}
}

func TestDeleteStreams_FailedDeleteKeepsFlag(t *testing.T) {
	// go2rtc answers the first DELETE with an error: the light stream
	// stays marked, so the next delete asks again.
	var (
		mu      sync.Mutex
		fail    = true
		deletes []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		src := r.URL.Query().Get("src")
		deletes = append(deletes, src)
		if fail && src == "porch"+go2rtcmgr.LightSuffix {
			http.Error(w, "config write failed", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	client := go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop())
	mgr, _ := newTestManager(t)
	cam := NewCamera(wyzeapi.CameraInfo{Name: "porch", Model: "HL_CFL2", MAC: "80482CAE6502"}, "hd", true, false)
	cam.streams.light.Store(true)

	mgr.stopStreams(context.Background(), client, cam, true)
	if !cam.streams.light.Load() {
		t.Fatal("light flag cleared after a failed delete")
	}

	mu.Lock()
	fail = false
	mu.Unlock()
	mgr.stopStreams(context.Background(), client, cam, true)
	if cam.streams.light.Load() {
		t.Error("light flag still set after the delete went through")
	}
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, d := range deletes {
		if d == "porch"+go2rtcmgr.LightSuffix {
			n++
		}
	}
	if n != 2 {
		t.Errorf("light stream deleted %d times, want 2", n)
	}
}

func TestDeleteStreams_UnreachableCountsAsGone(t *testing.T) {
	// A go2rtc that refuses the connection has no streams left.
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	client := go2rtcmgr.NewAPIClient(url, zerolog.Nop())
	mgr, _ := newTestManager(t)
	cam := NewCamera(wyzeapi.CameraInfo{Name: "porch", Model: "HL_CFL2", MAC: "80482CAE6502"}, "hd", true, false)
	cam.streams.light.Store(true)

	mgr.stopStreams(context.Background(), client, cam, true)
	if cam.streams.light.Load() {
		t.Error("light flag still set with go2rtc down")
	}
}

func TestStopStream_StaysStoppedUntilStart(t *testing.T) {
	// A go2rtc restart, a discovery refresh or a quality change does not
	// put a stopped camera back; a start does.
	r := &scriptedResolver{result: lanresolve.Result{Verified: true, Source: "cloud"}, checkOK: true}
	mgr, _ := newLanIPTestManager(t, r)
	cam := streamingV3(t, mgr, "pet_cam", "192.168.4.140")
	rec, client := newStreamRecorder(t)
	mgr.SetGo2RTCAPI(client)
	ctx := context.Background()

	mgr.StopStream(ctx, "pet_cam")
	mgr.Reregister(ctx)
	mgr.ConnectAll(ctx)
	mgr.registerStream(ctx, client, cam)

	rec.mu.Lock()
	_, put := rec.put["pet_cam"]
	rec.mu.Unlock()
	if put {
		t.Error("a stopped camera was put back in go2rtc")
	}
	if got := cam.GetState(); got != StateOffline {
		t.Errorf("state = %v after stop, want offline", got)
	}

	mgr.StartStream(ctx, "pet_cam")
	rec.mu.Lock()
	_, put = rec.put["pet_cam"]
	rec.mu.Unlock()
	if !put {
		t.Error("start did not put the camera back in go2rtc")
	}
	if got := cam.GetState(); got != StateStreaming {
		t.Errorf("state = %v after start, want streaming", got)
	}
}
