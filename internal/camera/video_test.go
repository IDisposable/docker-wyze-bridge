package camera

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/lanresolve"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestVideo_String(t *testing.T) {
	// Video statuses render as the strings StatusJSON reports, and an
	// out-of-range value reads as unknown.
	for v, want := range map[Video]string{VideoUnknown: "unknown", VideoIdle: "idle", VideoLive: "live", VideoNoVideo: "no_video", Video(99): "unknown"} {
		if got := v.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", v, got, want)
		}
	}
}

func TestObserveFlow_Transitions(t *testing.T) {
	// Walks the video status through each case: idle with nobody pulling,
	// live once bytes move (or the counter restarts), no_video after two
	// frozen polls, and no_video when go2rtc never connects.
	cam := newV3("cam", "10.0.0.1")
	now := time.Now()
	step := func(connected bool, consumers, bytes int) Video {
		_, cur := cam.observeFlow(connected, consumers, bytes, now)
		return cur
	}

	// Nobody pulling, go2rtc not dialed: idle.
	if v := step(false, 0, 0); v != VideoIdle {
		t.Errorf("idle poll = %v", v)
	}
	// A consumer appears and go2rtc dials; no bytes yet on the first
	// poll — don't panic, keep the previous status.
	if v := step(true, 1, 0); v != VideoIdle {
		t.Errorf("first quiet poll should keep idle, got %v", v)
	}
	// Bytes arrive: live, and lastVideo is stamped.
	if v := step(true, 1, 5000); v != VideoLive || cam.Snapshot().LastVideo.IsZero() {
		t.Errorf("bytes arrived: %v", v)
	}
	// Counter frozen with a consumer attached: one poll of grace...
	if v := step(true, 1, 5000); v != VideoLive {
		t.Errorf("one stalled poll should keep live, got %v", v)
	}
	// ...then no video.
	if v := step(true, 1, 5000); v != VideoNoVideo {
		t.Errorf("two stalled polls = %v, want no_video", v)
	}
	// go2rtc reconnects and the counter restarts low: that's flow.
	if v := step(true, 1, 300); v != VideoLive {
		t.Errorf("counter reset should read as live, got %v", v)
	}
	// Consumer gone, producer dropped: idle again.
	if v := step(false, 0, 0); v != VideoIdle {
		t.Errorf("back to idle: %v", v)
	}
	// Consumer pulling but go2rtc never connected (dial failing).
	step(false, 1, 0)
	if v := step(false, 1, 0); v != VideoNoVideo {
		t.Errorf("pulled but never connected = %v, want no_video", v)
	}
}

func TestResetFlow_OnLeavingStreaming(t *testing.T) {
	// Leaving streaming (an error or going offline) resets the video
	// status and poll counters so old stall counts don't carry over, but
	// lastVideo is kept as history.
	cam := newV3("cam", "10.0.0.1")
	cam.SetState(StateStreaming)
	cam.observeFlow(true, 1, 100, time.Now())
	cam.observeFlow(true, 1, 200, time.Now())
	if cam.Video() != VideoLive {
		t.Fatal("setup: should be live")
	}
	cam.IncrementError()
	if cam.Video() != VideoUnknown {
		t.Errorf("IncrementError should reset video to unknown, got %v", cam.Video())
	}
	if cam.Snapshot().LastVideo.IsZero() {
		t.Error("lastVideo is history and must survive a reset")
	}
	cam.SetState(StateStreaming)
	cam.SetState(StateOffline)
	if cam.Video() != VideoUnknown || cam.lastBytes != 0 || cam.stalledPolls != 0 {
		t.Error("SetState(offline) should reset the poll bookkeeping")
	}
}

// go2rtcFlowMock serves /api/streams with a controllable per-stream
// producer byte count and consumer count.
type go2rtcFlowMock struct {
	mu        sync.Mutex
	bytes     map[string]int
	consumers map[string]int
	connected map[string]bool
}

func newFlowMock(t *testing.T) (*go2rtcFlowMock, *go2rtcmgr.APIClient) {
	t.Helper()
	m := &go2rtcFlowMock{bytes: map[string]int{}, consumers: map[string]int{}, connected: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/streams" {
			w.WriteHeader(404)
			return
		}
		if r.Method != "GET" {
			w.WriteHeader(200)
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		out := map[string]interface{}{}
		for name := range m.connected {
			prod := map[string]interface{}{"url": "wyze://10.0.0.1"}
			if m.connected[name] {
				prod["remote_addr"] = "10.0.0.1:32761"
				prod["receivers"] = []map[string]int{{"bytes": m.bytes[name]}}
			}
			var cons []map[string]interface{}
			for i := 0; i < m.consumers[name]; i++ {
				cons = append(cons, map[string]interface{}{"format_name": "rtsp"})
			}
			out[name] = map[string]interface{}{"producers": []interface{}{prod}, "consumers": cons}
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return m, go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop())
}

func (m *go2rtcFlowMock) set(name string, connected bool, consumers, bytes int) {
	m.mu.Lock()
	m.connected[name], m.consumers[name], m.bytes[name] = connected, consumers, bytes
	m.mu.Unlock()
}

func TestHealthCheck_TracksVideoStatus(t *testing.T) {
	// HealthCheck feeds go2rtc's byte counts into the video status and
	// fires one OnVideoChange per transition without touching the state
	// machine. A stream go2rtc lost entirely still errors the camera.
	mock, api := newFlowMock(t)
	cfg := &config.Config{Quality: "hd", Audio: true, CamOverrides: map[string]config.CamOverride{}, RefreshInterval: time.Hour}
	mgr := NewManager(cfg, wyzeapi.NewClient(wyzeapi.Credentials{}, "test", zerolog.Nop()), api, zerolog.Nop())
	cam := newV3("side_garage", "10.0.0.1")
	cam.SetState(StateStreaming)
	mgr.cameras[cam.Name()] = cam
	var changes []string
	mgr.OnVideoChange(func(c *Camera, old, cur Video) { changes = append(changes, old.String()+">"+cur.String()) })
	ctx := context.Background()

	mock.set("side_garage", false, 0, 0)
	mgr.HealthCheck(ctx)
	mock.set("side_garage", true, 1, 1000)
	mgr.HealthCheck(ctx)
	mock.set("side_garage", true, 1, 1000) // frozen
	mgr.HealthCheck(ctx)
	mgr.HealthCheck(ctx)
	mock.set("side_garage", true, 1, 9000)
	mgr.HealthCheck(ctx)

	want := []string{"unknown>idle", "idle>live", "live>no_video", "no_video>live"}
	if len(changes) != len(want) {
		t.Fatalf("changes = %v, want %v", changes, want)
	}
	for i := range want {
		if changes[i] != want[i] {
			t.Errorf("[%d] = %s, want %s", i, changes[i], want[i])
		}
	}
	if cam.GetState() != StateStreaming {
		t.Errorf("video tracking must not touch the state machine: %v", cam.GetState())
	}
	st := cam.StatusJSON()
	if st["video"] != "live" || st["last_video"].(time.Time).IsZero() {
		t.Errorf("StatusJSON video=%v last_video=%v", st["video"], st["last_video"])
	}

	// A stream go2rtc lost entirely still goes through the existing
	// producers==0 → error path, not the video path.
	mock.mu.Lock()
	delete(mock.connected, "side_garage")
	mock.mu.Unlock()
	mgr.HealthCheck(ctx)
	if cam.GetState() != StateError {
		t.Errorf("missing stream should error the camera, got %v", cam.GetState())
	}
	if cam.Video() != VideoUnknown {
		t.Errorf("error state should reset video, got %v", cam.Video())
	}
}

func TestRecordStreamError(t *testing.T) {
	// A go2rtc stream error lands on the camera and flips it to no_video.
	// A TUTK discovery timeout also kicks one LAN recheck (not two inside
	// the gap); other errors and WebRTC cameras are recorded without one.
	r := &scriptedResolver{result: lanresolve.Result{Verified: true, Source: "cloud"}, checkOK: true}
	mgr, _ := newLanIPTestManager(t, r)
	cam := streamingV3(t, mgr, "side_garage", "10.0.0.1")
	bell := NewCamera(wyzeapi.CameraInfo{Name: "front_door", Model: "GW_DBD", MAC: "GW_DBD_80482C0D6B01"}, "hd", true, false)
	bell.SetState(StateStreaming)
	mgr.cameras["front_door"] = bell

	var errs, changes []string
	mgr.OnStreamError(func(c *Camera, msg string) { errs = append(errs, c.Name()+": "+msg) })
	mgr.OnVideoChange(func(c *Camera, old, cur Video) { changes = append(changes, c.Name()+":"+old.String()+">"+cur.String()) })
	checksBefore := len(r.checkCalls())
	ctx := context.Background()

	mgr.RecordStreamError(ctx, "side_garage", "wyze: connect failed: discovery timeout")

	snap := cam.Snapshot()
	if snap.LastError != "wyze: connect failed: discovery timeout" || snap.LastErrorAt.IsZero() || snap.Video != VideoNoVideo {
		t.Errorf("snapshot = video:%v err:%q at:%v", snap.Video, snap.LastError, snap.LastErrorAt)
	}
	if len(errs) != 1 || len(changes) != 1 || changes[0] != "side_garage:unknown>no_video" {
		t.Errorf("errs=%v changes=%v", errs, changes)
	}
	// A discovery timeout on a TUTK camera triggers an immediate LAN
	// recheck (one Check), but not twice inside the gap.
	if got := len(r.checkCalls()) - checksBefore; got != 1 {
		t.Errorf("rechecks after timeout = %d, want 1", got)
	}
	mgr.RecordStreamError(ctx, "side_garage", "wyze: connect failed: discovery timeout")
	if got := len(r.checkCalls()) - checksBefore; got != 1 {
		t.Errorf("second timeout inside the gap should not recheck again, got %d", got)
	}
	if len(changes) != 1 {
		t.Errorf("no_video → no_video must not fire a change: %v", changes)
	}

	// Other errors record but don't recheck; WebRTC cameras never do.
	mgr.RecordStreamError(ctx, "side_garage", "av login failed")
	mgr.RecordStreamError(ctx, "front_door", "websocket: close 1006 (abnormal closure): unexpected EOF")
	if got := len(r.checkCalls()) - checksBefore; got != 1 {
		t.Errorf("non-timeout errors triggered rechecks: %d", got)
	}
	if bell.Snapshot().LastError == "" || bell.Video() != VideoNoVideo {
		t.Error("doorbell error not recorded")
	}
	// Unknown stream names (go2rtc's own internal streams) are ignored.
	mgr.RecordStreamError(ctx, "nope", "whatever")
	if len(errs) != 4 {
		t.Errorf("errs = %v", errs)
	}
	// Flow coming back clears the status but keeps the error as history.
	cam.observeFlow(true, 1, 100, time.Now())
	if cam.Video() != VideoLive || cam.Snapshot().LastError == "" {
		t.Error("recovery should be live with the error kept as history")
	}
}

func TestRecordStreamError_TimeoutMovesCamera(t *testing.T) {
	// The whole point: a discovery timeout on a camera that changed
	// address gets it re-registered right away.
	r := &scriptedResolver{result: lanresolve.Result{Verified: true, Source: "cloud"}, checkOK: true}
	mgr, srcOf := newLanIPTestManager(t, r)
	streamingV3(t, mgr, "side_garage", "192.168.4.123")
	r.setResult(lanresolve.Result{IP: "192.168.4.151", Verified: true, Source: "sweep"}, false)

	mgr.RecordStreamError(context.Background(), "side_garage", "wyze: connect failed: discovery timeout")

	if src := srcOf("side_garage"); !strings.HasPrefix(src, "wyze://192.168.4.151?") {
		t.Errorf("go2rtc should have the new address, has %q", src)
	}
}

func TestObserveVideo_BrowserPullerCountsAsConsumer(t *testing.T) {
	// go2rtc lists no consumer for a stream it can't feed, so the
	// dashboard's open socket is what turns "idle" into "no video".
	mgr, _ := newTestManager(t)
	cam := NewCamera(wyzeapi.CameraInfo{Name: "attic", Model: "WYZE_CAKP2JFUS", MAC: "AABBCCDDEE01", LanIP: "10.0.0.9"}, "hd", true, false)
	cam.SetState(StateStreaming)
	now := time.Now()
	notConnected := &go2rtcmgr.StreamInfo{Producers: []go2rtcmgr.ProducerInfo{{URL: "wyze://10.0.0.9"}}}

	mgr.observeVideo(cam, notConnected, now, true)
	mgr.observeVideo(cam, notConnected, now.Add(30*time.Second), true)
	if cam.Video() != VideoIdle {
		t.Fatalf("nobody pulling: %v, want idle", cam.Video())
	}
	cam.AddPuller(1)
	mgr.observeVideo(cam, notConnected, now.Add(60*time.Second), true)
	mgr.observeVideo(cam, notConnected, now.Add(90*time.Second), true)
	if cam.Video() != VideoNoVideo {
		t.Errorf("browser pulling, nothing arriving: %v, want no_video", cam.Video())
	}
	cam.AddPuller(-1)
	cam.AddPuller(-1) // never below zero
	if cam.Pullers() != 0 {
		t.Errorf("pullers = %d", cam.Pullers())
	}
	mgr.observeVideo(cam, notConnected, now.Add(120*time.Second), true)
	if cam.Video() != VideoIdle {
		t.Errorf("socket gone: %v, want idle", cam.Video())
	}
}

func TestObserveVideo_LeavesPulledDeadStreamAlone(t *testing.T) {
	// A browser waiting on a stream whose dial failed is the player's
	// problem to retry (video-stream.js restarts it). The health poll
	// must not replace the stream under it while go2rtc is still
	// dialing: doing that every minute only churned the cameras. It
	// gets stuckPollsForRetry polls before retryIfStalled steps in.
	var mu sync.Mutex
	writes := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" || r.Method == "DELETE" {
			mu.Lock()
			writes++
			mu.Unlock()
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	mgr, _ := newLanIPTestManager(t, nil)
	mgr.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop()))
	cam := newV3("side_yard", "192.168.4.139")
	dead := &go2rtcmgr.StreamInfo{Producers: []go2rtcmgr.ProducerInfo{{URL: cam.StreamURL()}}}
	cam.AddPuller(1)
	now := time.Now()
	for i := 0; i < 4; i++ {
		mgr.observeVideo(cam, dead, now.Add(time.Duration(i)*30*time.Second), true)
	}
	if cam.Video() != VideoNoVideo {
		t.Errorf("video = %v, want no_video", cam.Video())
	}
	time.Sleep(50 * time.Millisecond) // anything async would have landed
	mu.Lock()
	defer mu.Unlock()
	if writes != 0 {
		t.Errorf("health poll wrote to go2rtc %d times, want 0", writes)
	}
}

func TestRecordStreamError_IgnoresConsumerSideErrors(t *testing.T) {
	// A snapshot asking for JPEG gets "codecs not matched" from go2rtc,
	// which says nothing about the camera. That must not mark a live
	// camera no_video, while a real camera-side error still does.
	mgr, _ := newLanIPTestManager(t, nil)
	cam := streamingV3(t, mgr, "pet_cam", "192.168.4.140")
	now := time.Now()
	cam.observeFlow(true, 1, 100, now)
	cam.observeFlow(true, 1, 200, now.Add(30*time.Second))
	mgr.RecordStreamError(context.Background(), "pet_cam", "codecs not matched: video:H264, audio:S16L => video:JPEG, video:RAW")
	if cam.Video() != VideoLive || cam.Snapshot().LastError != "" {
		t.Errorf("a snapshot's codec complaint must not mark a live camera: video=%v err=%q", cam.Video(), cam.Snapshot().LastError)
	}
	mgr.RecordStreamError(context.Background(), "pet_cam", "wyze: connect failed: discovery timeout")
	if cam.Video() != VideoNoVideo {
		t.Error("a camera-side error should still flip the badge")
	}
}

func TestRestartIfFrozen_ReplacesSilentConnectedStream(t *testing.T) {
	// Pet Cam on the NAS: go2rtc held a connected producer whose byte
	// counters stopped while two players waited, and stayed that way.
	// Two quiet polls with someone pulling → the stream is put back
	// once (a PUT, never a DELETE) and OnStreamRestart fires so the
	// players reconnect; a second quiet poll inside the gap does nothing.
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	mgr, _ := newLanIPTestManager(t, nil)
	mgr.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop()))
	cam := newV3("pet_cam", "192.168.4.140")
	mgr.cameras["pet_cam"] = cam
	cam.SetState(StateStreaming)
	restarted := make(chan string, 4)
	mgr.OnStreamRestart(func(c *Camera, _ string) { restarted <- c.Name() })

	frozen := &go2rtcmgr.StreamInfo{
		Producers: []go2rtcmgr.ProducerInfo{{
			URL:        cam.StreamURL(),
			RemoteAddr: "192.168.4.140:51772",
			Receivers:  []go2rtcmgr.ReceiverInfo{{Bytes: 1336414}},
		}},
		Consumers: []go2rtcmgr.ConsumerInfo{{}, {}},
	}
	now := time.Now()
	for i := range 3 {
		mgr.observeVideo(cam, frozen, now.Add(time.Duration(i)*30*time.Second), true)
	}
	select {
	case name := <-restarted:
		if name != "pet_cam" {
			t.Errorf("restarted %q", name)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("silent stream was not restarted")
	}
	mgr.observeVideo(cam, frozen, now.Add(100*time.Second), true)
	select {
	case <-restarted:
		t.Error("restarted twice inside frozenRestartGap")
	case <-time.After(100 * time.Millisecond):
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 || calls[0] != "PUT" {
		t.Errorf("go2rtc calls = %v, want one PUT", calls)
	}
}

func TestRestartIfFrozen_ReplacesSilentConnectedWebRTCStream(t *testing.T) {
	// A WebRTC/KVS camera (e.g. HL_CAM4 or GW_DBD) can negotiate SDP —
	// giving go2rtc a connected producer with a video receiver — yet
	// deliver 0 bytes or stall mid-stream. Two quiet polls with viewers
	// attached must replace the stream via PUT (never DELETE) and fire
	// OnStreamRestart, while publish-only Gwell P2P slots remain skipped.
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	mgr, _ := newLanIPTestManager(t, nil)
	mgr.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop()))

	cam := NewCamera(wyzeapi.CameraInfo{Name: "garage_v4", Model: "HL_CAM4", MAC: "AABBCCDDEE04"}, "hd", true, false)
	cam.SetForceWebRTC(true)
	cam.SetState(StateStreaming)
	mgr.cameras[cam.Name()] = cam

	gwellCam := NewCamera(wyzeapi.CameraInfo{Name: "window_og", Model: "GW_WC", MAC: "GW_WC_000000000001", LanIP: "192.168.4.50"}, "hd", true, false)
	gwellCam.SetState(StateStreaming)
	mgr.cameras[gwellCam.Name()] = gwellCam

	restarted := make(chan string, 4)
	mgr.OnStreamRestart(func(c *Camera, _ string) { restarted <- c.Name() })

	// SDP negotiated a video receiver, remote_addr is present, 0 bytes arriving.
	silentWebRTC := &go2rtcmgr.StreamInfo{
		Producers: []go2rtcmgr.ProducerInfo{{
			URL:        "webrtc:http://127.0.0.1:5080/internal/wyze/webrtc/garage_v4#format=wyze",
			RemoteAddr: "52.10.20.30:443",
			Receivers: []go2rtcmgr.ReceiverInfo{
				{Bytes: 0, Codec: go2rtcmgr.CodecInfo{Name: "H264", Type: "video"}},
			},
		}},
		Consumers: []go2rtcmgr.ConsumerInfo{{}},
	}
	now := time.Now()
	mgr.observeVideo(cam, silentWebRTC, now, true)
	mgr.observeVideo(cam, silentWebRTC, now.Add(30*time.Second), true)

	select {
	case name := <-restarted:
		if name != "garage_v4" {
			t.Errorf("restarted %q, want garage_v4", name)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("silent connected WebRTC stream was not restarted")
	}

	// Inside frozenRestartGap: must not restart again.
	mgr.observeVideo(cam, silentWebRTC, now.Add(60*time.Second), true)
	select {
	case <-restarted:
		t.Error("restarted WebRTC stream twice inside frozenRestartGap")
	case <-time.After(100 * time.Millisecond):
	}

	// Publish-only Gwell P2P slot must still be skipped by restartIfFrozen.
	mgr.restartIfFrozen(gwellCam, VideoNoVideo, true, 1, now)
	select {
	case name := <-restarted:
		t.Errorf("gwell publish-only stream %q should not be restarted by restartIfFrozen", name)
	case <-time.After(100 * time.Millisecond):
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 || calls[0] != "PUT" {
		t.Errorf("go2rtc calls = %v, want one PUT", calls)
	}
}

func TestRestartIfFrozen_WebRTCMidStreamFreezeWhileAudioContinues(t *testing.T) {
	// A WebRTC camera that was live and then stops delivering video
	// frames while audio packets keep flowing must still transition to
	// no_video and trigger a single PUT restart; an idle WebRTC camera
	// with no consumers must be left alone.
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	mgr, _ := newLanIPTestManager(t, nil)
	mgr.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop()))

	cam := NewCamera(wyzeapi.CameraInfo{Name: "front_bell", Model: "GW_DBD", MAC: "GW_DBD_80482C0D6B01"}, "hd", true, false)
	cam.SetState(StateStreaming)
	mgr.cameras[cam.Name()] = cam

	restarted := make(chan string, 4)
	mgr.OnStreamRestart(func(c *Camera, reason string) { restarted <- c.Name() + ":" + reason })

	makeInfo := func(video, audio, consumers int) *go2rtcmgr.StreamInfo {
		var cons []go2rtcmgr.ConsumerInfo
		for range consumers {
			cons = append(cons, go2rtcmgr.ConsumerInfo{})
		}
		return &go2rtcmgr.StreamInfo{
			Producers: []go2rtcmgr.ProducerInfo{{
				URL:        "webrtc:http://127.0.0.1:5080/internal/wyze/webrtc/front_bell#format=wyze",
				RemoteAddr: "52.10.20.30:443",
				Receivers: []go2rtcmgr.ReceiverInfo{
					{Bytes: video, Codec: go2rtcmgr.CodecInfo{Name: "H264", Type: "video"}},
					{Bytes: audio, Codec: go2rtcmgr.CodecInfo{Name: "OPUS", Type: "audio"}},
				},
			}},
			Consumers: cons,
		}
	}

	now := time.Now()
	// Live video + audio.
	mgr.observeVideo(cam, makeInfo(10000, 1000, 1), now, true)
	mgr.observeVideo(cam, makeInfo(20000, 2000, 1), now.Add(30*time.Second), true)
	if cam.Video() != VideoLive {
		t.Fatalf("expected VideoLive while bytes advance, got %v", cam.Video())
	}

	// Video freezes at 20000 while audio keeps growing, but 0 consumers:
	// must NOT restart while nobody is watching.
	mgr.observeVideo(cam, makeInfo(20000, 3000, 0), now.Add(60*time.Second), true)
	mgr.observeVideo(cam, makeInfo(20000, 4000, 0), now.Add(90*time.Second), true)
	select {
	case got := <-restarted:
		t.Fatalf("restarted idle WebRTC camera with 0 consumers: %q", got)
	case <-time.After(100 * time.Millisecond):
	}

	// Now a viewer is attached while video remains frozen at 20000:
	// triggers a single PUT restart.
	mgr.observeVideo(cam, makeInfo(20000, 5000, 1), now.Add(120*time.Second), true)
	select {
	case got := <-restarted:
		if got != "front_bell:connected but silent" {
			t.Errorf("OnStreamRestart = %q, want front_bell:connected but silent", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("frozen WebRTC stream with viewer attached was not restarted")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 || calls[0] != "PUT" {
		t.Errorf("go2rtc calls = %v, want [PUT]", calls)
	}
}

func TestObserveVideo_AudioAloneIsNotVideo(t *testing.T) {
	// go2rtc tags each receiver with what it carries. A camera whose
	// video stopped while audio keeps coming has moving byte totals
	// and no picture; counting the video receiver alone calls it.
	mgr, _ := newLanIPTestManager(t, nil)
	cam := newV3("pet_cam", "192.168.4.140")
	cam.SetState(StateStreaming)
	mgr.cameras["pet_cam"] = cam
	info := func(video, audio int) *go2rtcmgr.StreamInfo {
		return &go2rtcmgr.StreamInfo{
			Producers: []go2rtcmgr.ProducerInfo{{
				Source:     cam.StreamURL(),
				RemoteAddr: "192.168.4.140:51772",
				Receivers: []go2rtcmgr.ReceiverInfo{
					{Bytes: video, Codec: go2rtcmgr.CodecInfo{Type: "video"}},
					{Bytes: audio, Codec: go2rtcmgr.CodecInfo{Type: "audio"}},
				},
			}},
			Consumers: []go2rtcmgr.ConsumerInfo{{}},
		}
	}
	now := time.Now()
	mgr.observeVideo(cam, info(1000, 1000), now, true)
	mgr.observeVideo(cam, info(2000, 2000), now.Add(30*time.Second), true)
	if cam.Video() != VideoLive {
		t.Fatalf("video moving: %v, want live", cam.Video())
	}
	mgr.observeVideo(cam, info(2000, 3000), now.Add(60*time.Second), true)
	mgr.observeVideo(cam, info(2000, 4000), now.Add(90*time.Second), true)
	if cam.Video() != VideoNoVideo {
		t.Errorf("audio moving, video frozen: %v, want no_video", cam.Video())
	}
}

func TestHealthCheck_GwellP2PStatusOnly(t *testing.T) {
	// The Doorbell Duo is Gwell by lineage but streams over WebRTC
	// through go2rtc, so it is polled like any other stream. A camera
	// gwell-proxy feeds gets its video status tracked, but is never
	// moved out of Streaming, even with no producer in go2rtc's table.
	mock, api := newFlowMock(t)
	cfg := &config.Config{Quality: "hd", Audio: true, CamOverrides: map[string]config.CamOverride{}, RefreshInterval: time.Hour, GwellEnabled: true}
	mgr := NewManager(cfg, wyzeapi.NewClient(wyzeapi.Credentials{}, "test", zerolog.Nop()), api, zerolog.Nop())
	bell := NewCamera(wyzeapi.CameraInfo{Name: "front_door", Model: "GW_DBD", MAC: "GW_DBD_80482C0D6B01"}, "hd", true, false)
	bell.SetState(StateStreaming)
	mgr.cameras["front_door"] = bell
	window := NewCamera(wyzeapi.CameraInfo{Name: "window", Model: "GW_WC", MAC: "GW_WC_000000000001", LanIP: "192.168.4.50"}, "hd", true, false)
	window.SetState(StateStreaming)
	mgr.cameras["window"] = window

	mock.set("front_door", true, 1, 1000)
	mgr.HealthCheck(context.Background())
	mock.set("front_door", true, 1, 9000)
	mgr.HealthCheck(context.Background())

	if bell.Video() != VideoLive {
		t.Errorf("doorbell video = %v, want live", bell.Video())
	}
	if window.GetState() != StateStreaming || window.Video() != VideoIdle {
		t.Errorf("gwell-proxy camera before publish: state=%v video=%v, want streaming and idle", window.GetState(), window.Video())
	}

	mock.set("window", true, 1, 500)
	mgr.HealthCheck(context.Background())
	mock.set("window", true, 1, 4000)
	mgr.HealthCheck(context.Background())
	if window.Video() != VideoLive {
		t.Errorf("gwell-proxy camera publishing: video=%v, want live", window.Video())
	}
}

func TestRecordStreamError_GwellNoPublisher(t *testing.T) {
	_, api := newFlowMock(t)
	cfg := &config.Config{Quality: "hd", Audio: true, CamOverrides: map[string]config.CamOverride{}, RefreshInterval: time.Hour, GwellEnabled: true}
	mgr := NewManager(cfg, wyzeapi.NewClient(wyzeapi.Credentials{}, "test", zerolog.Nop()), api, zerolog.Nop())
	og := NewCamera(wyzeapi.CameraInfo{Name: "og", Model: "GW_GC1", MAC: "GW_GC1_80482C8E1563"}, "hd", true, false)
	og.SetState(StateStreaming)
	mgr.cameras["og"] = og
	tutk := NewCamera(wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS", MAC: "D03F27131EFC", LanIP: "192.168.1.56"}, "hd", true, false)
	tutk.SetState(StateStreaming)
	mgr.cameras["v3"] = tutk

	mgr.RecordStreamError(context.Background(), "og", "webrtc/offer: streams: unknown error")
	mgr.RecordStreamError(context.Background(), "v3", "unknown error")

	if got := og.Snapshot().LastError; got != gwellNoPublisher {
		t.Errorf("gwell last error = %q, want %q", got, gwellNoPublisher)
	}
	if got := tutk.Snapshot().LastError; got != "unknown error" {
		t.Errorf("tutk last error = %q, want go2rtc's text", got)
	}
}
