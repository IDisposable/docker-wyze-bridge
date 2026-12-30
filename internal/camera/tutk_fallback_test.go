package camera

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// recordRouteFailure is the promotion primitive; these tests exercise
// it in isolation from the connect/health-check plumbing so a broken
// stream mock can't obscure the state-machine logic. See
// DOCS/TUTK_WEBRTC_FALLBACK_DESIGN.md.

func newTUTKCam(t *testing.T, name, model string) *Camera {
	t.Helper()
	return NewCamera(wyzeapi.CameraInfo{
		Name:  name,
		Model: model,
		MAC:   "AABBCCDD" + name,
	}, "hd", true, false)
}

func TestRecordTUTKFailure_PromotesAtThreshold(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.TUTKFallbackThreshold = 3
	cam := newTUTKCam(t, "v4", "HL_CAM4")
	mgr.cameras["v4"] = cam

	var fallbacks []string
	mgr.OnProtocolFallback(func(camName, oldP, newP string, streak int) {
		if oldP != "tutk" || newP != "webrtc" || streak != 3 {
			t.Errorf("callback args: cam=%s old=%s new=%s streak=%d", camName, oldP, newP, streak)
		}
		fallbacks = append(fallbacks, camName)
	})

	for i := 1; i <= 3; i++ {
		mgr.recordRouteFailure(cam, "tutk")
		if i < 3 && cam.ForceWebRTC() {
			t.Fatalf("promoted early (after %d failures, threshold=3)", i)
		}
	}
	if !cam.ForceWebRTC() {
		t.Fatal("should have been promoted at threshold=3")
	}
	if len(fallbacks) != 1 {
		t.Errorf("callback should fire exactly once, got %d", len(fallbacks))
	}
	// After promotion, streamSourceFor returns the WebRTC URL.
	u, p := mgr.streamSourceFor(cam)
	if p != "webrtc" {
		t.Errorf("post-promotion protocol = %q, want webrtc", p)
	}
	if u == "" {
		t.Error("post-promotion URL should be non-empty (webrtc:… source)")
	}
}

func TestRecordTUTKFailure_ResetsOnSuccessfulStreaming(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.TUTKFallbackThreshold = 5
	cam := newTUTKCam(t, "v4", "HL_CAM4")

	// 4 failures then a successful Streaming — streak resets.
	for range 4 {
		mgr.recordRouteFailure(cam, "tutk")
	}
	if cam.TUTKFailStreak() != 4 {
		t.Fatalf("streak = %d, want 4 before reset", cam.TUTKFailStreak())
	}
	cam.SetState(StateStreaming)
	if cam.TUTKFailStreak() != 0 {
		t.Fatalf("streak should reset on Streaming, got %d", cam.TUTKFailStreak())
	}
	// Now 4 more failures — should NOT promote (would take a full 5).
	for range 4 {
		mgr.recordRouteFailure(cam, "tutk")
	}
	if cam.ForceWebRTC() {
		t.Error("should not promote — streak reset after streaming means it takes another 5")
	}
}

func TestRecordRouteFailure_GwellToWebRTCAndBack(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.TUTKFallbackThreshold = 2
	mgr.cfg.GwellEnabled = true
	var moves []string
	mgr.OnProtocolFallback(func(_, oldP, newP string, _ int) { moves = append(moves, oldP+">"+newP) })

	duo := newTUTKCam(t, "duo", "GW_DUO")
	mgr.recordRouteFailure(duo, "gwell")
	if duo.ForceWebRTC() || !mgr.recordRouteFailure(duo, "gwell") {
		t.Fatal("GW_DUO not promoted on the second failure")
	}
	for range promotedWebRTCDemoteThreshold {
		mgr.recordPromotedWebRTCFailureAt(duo, "webrtc", time.Now())
	}
	if _, _, p := duo.streamRoute(); p != "gwell" {
		t.Errorf("route after the WebRTC failures = %s, want gwell", p)
	}
	if want := []string{"gwell>webrtc", "webrtc>gwell"}; !slices.Equal(moves, want) {
		t.Errorf("moves = %v, want %v", moves, want)
	}

	// Without gwell-proxy the camera stays on WebRTC.
	mgr.cfg.GwellEnabled = false
	duo.SetForceWebRTC(true)
	for range promotedWebRTCDemoteThreshold + 1 {
		mgr.recordPromotedWebRTCFailureAt(duo, "webrtc", time.Now())
	}
	if !duo.ForceWebRTC() {
		t.Error("demoted to Gwell with gwell-proxy off")
	}
}

func TestRecordRouteFailure_IgnoresOtherRoutes(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.TUTKFallbackThreshold = 2

	// The OG is Gwell with no WebRTC route.
	gwell := newTUTKCam(t, "og", "GW_GC1")
	for range 10 {
		mgr.recordRouteFailure(gwell, "gwell")
	}
	if gwell.TUTKFailStreak() != 0 || gwell.ForceWebRTC() {
		t.Errorf("OG failures shouldn't bump streak or promote: streak=%d forced=%v",
			gwell.TUTKFailStreak(), gwell.ForceWebRTC())
	}

	// Already-WebRTC camera, same story.
	webrtc := newTUTKCam(t, "bell", "AN_RDB1")
	for range 10 {
		mgr.recordRouteFailure(webrtc, "webrtc")
	}
	if webrtc.TUTKFailStreak() != 0 || webrtc.ForceWebRTC() {
		t.Errorf("webrtc failures shouldn't bump streak or promote")
	}
}

func TestRecordTUTKFailure_NoWebRTCRouteNeverPromotes(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.TUTKFallbackThreshold = 2
	cam := newTUTKCam(t, "v3", "WYZE_CAKP2JFUS")
	for range 10 {
		if mgr.recordRouteFailure(cam, "tutk") {
			t.Fatal("V3 promoted to WebRTC")
		}
	}
	if cam.ForceWebRTC() || cam.TUTKFailStreak() != 0 {
		t.Errorf("forced=%v streak=%d, want false and 0", cam.ForceWebRTC(), cam.TUTKFailStreak())
	}
	if _, p := mgr.streamSourceFor(cam); p != "tutk" {
		t.Errorf("protocol = %q, want tutk", p)
	}
}

func TestRecordTUTKFailure_ThresholdZeroDisables(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.TUTKFallbackThreshold = 0
	cam := newTUTKCam(t, "v4", "HL_CAM4")
	for range 100 {
		mgr.recordRouteFailure(cam, "tutk")
	}
	if cam.ForceWebRTC() {
		t.Error("threshold=0 should disable auto-fallback")
	}
	if cam.TUTKFailStreak() != 0 {
		t.Errorf("streak = %d, want 0 when disabled", cam.TUTKFailStreak())
	}
}

func TestRecordTUTKFailure_AlreadyPromotedIsNoOp(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.TUTKFallbackThreshold = 3
	cam := newTUTKCam(t, "v4", "HL_CAM4")
	cam.SetForceWebRTC(true)

	var called int
	mgr.OnProtocolFallback(func(string, string, string, int) { called++ })

	for range 20 {
		mgr.recordRouteFailure(cam, "tutk")
	}
	if called != 0 {
		t.Errorf("fallback callback should not fire when already forced — fired %d times", called)
	}
	if cam.TUTKFailStreak() != 0 {
		t.Errorf("streak should stay 0 on already-promoted camera, got %d", cam.TUTKFailStreak())
	}
}

func TestStreamSourceFor_ForceWebRTCOverridesRegistry(t *testing.T) {
	mgr, _ := newTestManager(t)

	// Baseline: HL_CAM4 defaults to TUTK.
	cam := newTUTKCam(t, "v4", "HL_CAM4")
	if _, p := mgr.streamSourceFor(cam); p != "tutk" {
		t.Fatalf("HL_CAM4 baseline protocol = %q, want tutk", p)
	}
	// Force flag flips the routing decision.
	cam.SetForceWebRTC(true)
	if u, p := mgr.streamSourceFor(cam); p != "webrtc" || u == "" {
		t.Errorf("post-force protocol = %q url = %q, want (webrtc, non-empty)", p, u)
	}
}

// newFallbackRetryMgr wires a Manager with a recording go2rtc mock,
// BridgePort=5080, and one streaming HL_CAM4 on TUTK.
func newFallbackRetryMgr(t *testing.T, threshold int) (*Manager, *Camera, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var srcs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The camera's own stream only, not its light stream.
		if r.Method == http.MethodPut && !strings.HasSuffix(r.URL.Query().Get("name"), go2rtcmgr.LightSuffix) {
			mu.Lock()
			srcs = append(srcs, r.URL.Query().Get("src"))
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	mgr, _ := newLanIPTestManager(t, nil)
	mgr.cfg.TUTKFallbackThreshold = threshold
	mgr.cfg.BridgePort = 5080
	mgr.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop()))

	cam := NewCamera(wyzeapi.CameraInfo{
		Name:  "garage_v4",
		Model: "HL_CAM4",
		MAC:   "AABBCCDDEE04",
		LanIP: "192.168.2.208",
		P2PID: "UIDV4012345678901234",
		ENR:   "enr",
		DTLS:  true,
	}, "hd", true, false)
	cam.SetState(StateStreaming)
	mgr.cameras[cam.Name()] = cam

	return mgr, cam, func() []string {
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		out := make([]string, len(srcs))
		copy(out, srcs)
		return out
	}
}

func TestRetryIfStalled_PromotesTUTKToWebRTCAfterThreshold(t *testing.T) {
	// Real TUTK dial failures (where go2rtc keeps the bare producer
	// entry and never drops Producers to 0) must increment the TUTK
	// failure streak on each retry attempt and immediately register the
	// WebRTC shim URL on the promoting PUT.
	mgr, cam, srcs := newFallbackRetryMgr(t, 3)

	var fallbackCount int
	mgr.OnProtocolFallback(func(name, oldP, newP string, streak int) {
		fallbackCount++
		if name != "garage_v4" || oldP != "tutk" || newP != "webrtc" || streak != 3 {
			t.Errorf("unexpected fallback args: %s %s->%s streak=%d", name, oldP, newP, streak)
		}
	})
	restarted := make(chan string, 8)
	mgr.OnStreamRestart(func(c *Camera, reason string) {
		restarted <- reason
	})

	now := time.Now()
	cam.recordError("wyze: connect failed: discovery timeout", now)

	// Attempt 1: TUTK PUT, streak 1.
	mgr.retryIfStalled(cam, false, 0, now)
	if cam.ForceWebRTC() || cam.TUTKFailStreak() != 1 {
		t.Fatalf("after attempt 1: forced=%v streak=%d", cam.ForceWebRTC(), cam.TUTKFailStreak())
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for attempt 1 restart")
	}

	// Poll inside backoff window: must not bump streak or promote.
	mgr.retryIfStalled(cam, false, 0, now.Add(10*time.Second))
	if cam.ForceWebRTC() || cam.TUTKFailStreak() != 1 {
		t.Fatalf("inside backoff: forced=%v streak=%d, want false/1", cam.ForceWebRTC(), cam.TUTKFailStreak())
	}

	// Attempt 2 (after 1m backoff): TUTK PUT, streak 2.
	t2 := now.Add(2 * time.Minute)
	cam.recordError("wyze: K10001 failed: timeout waiting for response", t2)
	mgr.retryIfStalled(cam, false, 0, t2)
	if cam.ForceWebRTC() || cam.TUTKFailStreak() != 2 {
		t.Fatalf("after attempt 2: forced=%v streak=%d", cam.ForceWebRTC(), cam.TUTKFailStreak())
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for attempt 2 restart")
	}

	// Attempt 3 (after 2m backoff): hits threshold=3, promotes BEFORE
	// registering the stream so this PUT already carries the WebRTC URL.
	t3 := t2.Add(3 * time.Minute)
	cam.recordError("wyze: connect failed: discovery timeout", t3)
	mgr.retryIfStalled(cam, false, 0, t3)

	if !cam.ForceWebRTC() {
		t.Fatal("camera should be promoted to WebRTC on attempt 3")
	}
	if fallbackCount != 1 {
		t.Errorf("OnProtocolFallback fired %d times, want 1", fallbackCount)
	}
	if streak, _, _ := cam.retryState(); streak != 0 {
		t.Errorf("videoFailStreak = %d after promotion, want 0 (fresh backoff for WebRTC)", streak)
	}

	select {
	case r := <-restarted:
		if !strings.Contains(r, "WebRTC") {
			t.Errorf("attempt 3 restart reason = %q, want mention of WebRTC", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for promoting restart")
	}

	got := srcs()
	if len(got) != 3 {
		t.Fatalf("go2rtc PUT count = %d (%v), want 3", len(got), got)
	}
	if !strings.HasPrefix(got[0], "wyze://") || !strings.HasPrefix(got[1], "wyze://") {
		t.Errorf("first two PUTs should use TUTK wyze://, got %v", got[:2])
	}
	wantWebRTC := "webrtc:http://127.0.0.1:5080/internal/wyze/webrtc/garage_v4#format=wyze"
	if got[2] != wantWebRTC {
		t.Errorf("promoting PUT src = %q, want %q", got[2], wantWebRTC)
	}
}

func TestRetryIfStalled_VideoFlowResetsTUTKFailStreak(t *testing.T) {
	mgr, cam, _ := newFallbackRetryMgr(t, 3)

	t1 := time.Now()
	cam.recordError("wyze: connect failed: discovery timeout", t1)
	mgr.retryIfStalled(cam, false, 0, t1)
	t2 := t1.Add(2 * time.Minute)
	cam.recordError("wyze: connect failed: discovery timeout", t2)
	mgr.retryIfStalled(cam, false, 0, t2)
	if cam.TUTKFailStreak() != 2 {
		t.Fatalf("streak = %d, want 2", cam.TUTKFailStreak())
	}

	// Real video arriving must heal the TUTK fail streak.
	t3 := t2.Add(30 * time.Second)
	cam.observeFlow(true, 1, 8192, t3)
	if cam.TUTKFailStreak() != 0 {
		t.Fatalf("streak after video = %d, want 0", cam.TUTKFailStreak())
	}

	// Two more failures later must not promote (threshold is 3).
	t4 := t3.Add(5 * time.Minute)
	cam.recordError("wyze: connect failed: discovery timeout", t4)
	mgr.retryIfStalled(cam, false, 0, t4)
	t5 := t4.Add(2 * time.Minute)
	cam.recordError("wyze: connect failed: discovery timeout", t5)
	mgr.retryIfStalled(cam, false, 0, t5)
	if cam.ForceWebRTC() {
		t.Error("promoted prematurely after streak was reset by live video")
	}
}

func TestRetryIfStalled_LanAbsentDoesNotPromote(t *testing.T) {
	mgr, cam, srcs := newFallbackRetryMgr(t, 2)
	cam.noteLanMisses(lanAbsentAfter)

	now := time.Now()
	for i := range 4 {
		ts := now.Add(time.Duration(i*5) * time.Minute)
		cam.recordError("wyze: connect failed: discovery timeout", ts)
		mgr.retryIfStalled(cam, false, 0, ts)
	}
	if cam.ForceWebRTC() || cam.TUTKFailStreak() != 0 {
		t.Errorf("off-LAN camera should never promote: forced=%v streak=%d", cam.ForceWebRTC(), cam.TUTKFailStreak())
	}
	if got := srcs(); len(got) != 0 {
		t.Errorf("go2rtc PUTs = %d, want 0", len(got))
	}
}

func TestRetryIfStalled_StuckConsumersWithoutErrorPromotes(t *testing.T) {
	mgr, cam, srcs := newFallbackRetryMgr(t, 2)
	restarted := make(chan string, 4)
	mgr.OnStreamRestart(func(c *Camera, reason string) { restarted <- reason })
	now := time.Now()

	// Cycle 1: stuckPollsForRetry polls with consumers and no video.
	for i := range stuckPollsForRetry {
		mgr.retryIfStalled(cam, false, 1, now.Add(time.Duration(i)*30*time.Second))
	}
	if cam.ForceWebRTC() || cam.TUTKFailStreak() != 1 {
		t.Fatalf("after cycle 1: forced=%v streak=%d", cam.ForceWebRTC(), cam.TUTKFailStreak())
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cycle 1 restart")
	}

	// Cycle 2: another stuckPollsForRetry polls past backoff → promotes.
	base2 := now.Add(5 * time.Minute)
	for i := range stuckPollsForRetry {
		mgr.retryIfStalled(cam, false, 1, base2.Add(time.Duration(i)*30*time.Second))
	}
	if !cam.ForceWebRTC() {
		t.Fatal("camera should promote to WebRTC after repeated stuck-consumer restarts")
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cycle 2 promoting restart")
	}
	got := srcs()
	if len(got) != 2 || !strings.HasPrefix(got[0], "wyze://") || !strings.HasPrefix(got[1], "webrtc:http://") {
		t.Errorf("go2rtc PUTs = %v, want [wyze://..., webrtc:http://...]", got)
	}
}

func TestRetryIfStalled_ThresholdZeroNeverPromotes(t *testing.T) {
	mgr, cam, srcs := newFallbackRetryMgr(t, 0)
	now := time.Now()
	for i := range 5 {
		ts := now.Add(time.Duration(i*11) * time.Minute)
		cam.recordError("wyze: connect failed: discovery timeout", ts)
		mgr.retryIfStalled(cam, false, 0, ts)
	}
	if cam.ForceWebRTC() {
		t.Error("promoted despite TUTKFallbackThreshold=0")
	}
	for _, s := range srcs() {
		if !strings.HasPrefix(s, "wyze://") {
			t.Errorf("expected TUTK URL when fallback disabled, got %q", s)
		}
	}
}

func TestRetryIfStalled_IdleRetryOnSameErrorDoesNotBurnTUTKStrikes(t *testing.T) {
	// Re-retrying an idle camera (consumers=0) on the same pre-restart
	// connect error must widen backoff as normal without burning extra
	// TUTK fallback strikes for dials go2rtc never attempted.
	mgr, cam, _ := newFallbackRetryMgr(t, 3)
	restarted := make(chan string, 8)
	mgr.OnStreamRestart(func(c *Camera, reason string) { restarted <- reason })

	base := time.Now()
	cam.recordError("wyze: connect failed: discovery timeout", base)

	// Attempt 1: genuine failure (prevRestart is zero) → streak 1.
	mgr.retryIfStalled(cam, false, 0, base)
	<-restarted
	if cam.TUTKFailStreak() != 1 || cam.ForceWebRTC() {
		t.Fatalf("after attempt 1: streak=%d forced=%v, want 1/false", cam.TUTKFailStreak(), cam.ForceWebRTC())
	}

	// Subsequent backoff retries on the SAME old error (no new recordError,
	// consumers=0): must still retry, but must NOT bump tutkFailStreak.
	for _, offset := range []time.Duration{2 * time.Minute, 5 * time.Minute, 9 * time.Minute} {
		mgr.retryIfStalled(cam, false, 0, base.Add(offset))
		<-restarted
	}

	if cam.TUTKFailStreak() != 1 {
		t.Errorf("tutkFailStreak = %d after idle retries on same error, want 1", cam.TUTKFailStreak())
	}
	if cam.ForceWebRTC() {
		t.Error("idle retries on one stale error must not promote camera to WebRTC")
	}
	if streak, _, _ := cam.retryState(); streak != 4 {
		t.Errorf("videoFailStreak = %d, want 4 (backoff still widens)", streak)
	}
}

func TestRetryIfStalled_PrePromotionErrorDoesNotTearDownPromotedWebRTC(t *testing.T) {
	// After promoting TUTK → WebRTC, the old TUTK connect error must not
	// remain "fresh" and immediately tear down the newly promoted WebRTC
	// stream on the next health poll.
	mgr, cam, srcs := newFallbackRetryMgr(t, 2)
	restarted := make(chan string, 8)
	mgr.OnStreamRestart(func(c *Camera, reason string) { restarted <- reason })

	t1 := time.Now()
	cam.recordError("wyze: connect failed: discovery timeout", t1)
	mgr.retryIfStalled(cam, false, 0, t1)
	<-restarted

	t2 := t1.Add(2 * time.Minute)
	cam.recordError("wyze: connect failed: discovery timeout", t2)
	mgr.retryIfStalled(cam, false, 0, t2)
	<-restarted

	if !cam.ForceWebRTC() {
		t.Fatal("expected promotion on attempt 2")
	}

	// Poll repeatedly inside errorFreshFor (10m) of the old TUTK error:
	// no new WebRTC error has arrived, so no restarts should fire.
	for _, offset := range []time.Duration{30 * time.Second, 2 * time.Minute, 5 * time.Minute} {
		mgr.retryIfStalled(cam, false, 0, t2.Add(offset))
	}

	if got := srcs(); len(got) != 2 {
		t.Fatalf("go2rtc PUT count = %d (%v), want 2 (no post-promotion churn)", len(got), got)
	}
	if cam.PromotedWebRTCFailStreak() != 0 {
		t.Errorf("promotedWebRTCFailStreak = %d, want 0", cam.PromotedWebRTCFailStreak())
	}
	if streak, _, _ := cam.retryState(); streak != 0 {
		t.Errorf("videoFailStreak = %d, want 0", streak)
	}
}

func TestRetryIfStalled_PromotedWebRTCFailureDemotesBackToTUTK(t *testing.T) {
	// A TUTK camera that gets promoted to WebRTC while wedged (or on a
	// model without KVS WebRTC) must demote back to TUTK if promoted
	// WebRTC also fails without ever delivering live video.
	mgr, cam, srcs := newFallbackRetryMgr(t, 2)
	cam.Info.Model = "HL_CFL2" // Floodlight V2 (TUTK default)

	type transition struct {
		oldP, newP string
		streak     int
	}
	var events []transition
	mgr.OnProtocolFallback(func(_ string, oldP, newP string, streak int) {
		events = append(events, transition{oldP, newP, streak})
	})
	restarted := make(chan string, 8)
	mgr.OnStreamRestart(func(c *Camera, reason string) { restarted <- reason })

	// 2 real TUTK failures → promote to WebRTC.
	t1 := time.Now()
	cam.recordError("wyze: connect failed: discovery timeout", t1)
	mgr.retryIfStalled(cam, false, 0, t1)
	<-restarted

	t2 := t1.Add(2 * time.Minute)
	cam.recordError("wyze: connect failed: discovery timeout", t2)
	mgr.retryIfStalled(cam, false, 0, t2)
	<-restarted
	if !cam.ForceWebRTC() {
		t.Fatal("camera should be promoted to WebRTC")
	}

	// WebRTC failure #1 (fresh KVS error after promotion): retries WebRTC once.
	t3 := t2.Add(1 * time.Minute)
	cam.recordError("webrtc: 502 Bad Gateway", t3)
	mgr.retryIfStalled(cam, false, 1, t3)
	<-restarted
	if !cam.ForceWebRTC() || cam.PromotedWebRTCFailStreak() != 1 {
		t.Fatalf("after WebRTC failure 1: forced=%v streak=%d, want true/1",
			cam.ForceWebRTC(), cam.PromotedWebRTCFailStreak())
	}

	// WebRTC failure #2 (still zero video since promotion): demotes back to TUTK.
	t4 := t3.Add(2 * time.Minute)
	cam.recordError("webrtc: 502 Bad Gateway", t4)
	mgr.retryIfStalled(cam, false, 1, t4)
	reason := <-restarted

	if cam.ForceWebRTC() {
		t.Fatal("camera should have demoted back to TUTK after repeated promoted WebRTC failures")
	}
	if !strings.Contains(reason, "demoted") {
		t.Errorf("demoting restart reason = %q, want a mention of the demotion", reason)
	}
	if cam.PromotedWebRTCFailStreak() != 0 || cam.TUTKFailStreak() != 0 {
		t.Errorf("streaks after demotion: webrtc=%d tutk=%d, want 0/0",
			cam.PromotedWebRTCFailStreak(), cam.TUTKFailStreak())
	}
	if streak, _, _ := cam.retryState(); streak != 0 {
		t.Errorf("videoFailStreak = %d after demotion, want 0", streak)
	}
	if len(events) != 2 || events[0] != (transition{"tutk", "webrtc", 2}) || events[1] != (transition{"webrtc", "tutk", 2}) {
		t.Errorf("fallback events = %+v, want [tutk->webrtc(2), webrtc->tutk(2)]", events)
	}

	// Pre-demotion WebRTC error must not immediately tear down the restored TUTK stream.
	mgr.retryIfStalled(cam, false, 0, t4.Add(1*time.Minute))

	got := srcs()
	if len(got) != 4 {
		t.Fatalf("go2rtc PUT count = %d (%v), want 4", len(got), got)
	}
	if !strings.HasPrefix(got[0], "wyze://") ||
		!strings.HasPrefix(got[1], "webrtc:http://") ||
		!strings.HasPrefix(got[2], "webrtc:http://") ||
		!strings.HasPrefix(got[3], "wyze://") {
		t.Errorf("PUT sequence = %v, want [wyze, webrtc, webrtc, wyze]", got)
	}
}

func TestRetryIfStalled_VerifiedPromotedWebRTCStaysOnWebRTC(t *testing.T) {
	// Once promoted WebRTC delivers live video, a later transient WebRTC
	// outage must NOT demote the camera back to broken TUTK.
	mgr, cam, _ := newFallbackRetryMgr(t, 1)
	restarted := make(chan string, 8)
	mgr.OnStreamRestart(func(c *Camera, reason string) { restarted <- reason })

	t1 := time.Now()
	cam.recordError("wyze: connect failed: discovery timeout", t1)
	mgr.retryIfStalled(cam, false, 0, t1)
	<-restarted
	if !cam.ForceWebRTC() {
		t.Fatal("expected promotion on attempt 1")
	}

	// Live video arrives over WebRTC → proves WebRTC works on this camera.
	tLive := t1.Add(30 * time.Second)
	cam.observeFlow(true, 1, 16384, tLive)

	// Later, WebRTC hits several transient errors (e.g. Wi-Fi / cloud blip).
	for i := 1; i <= 3; i++ {
		ts := tLive.Add(time.Duration(i*5) * time.Minute)
		cam.recordError("webrtc: i/o timeout", ts)
		mgr.retryIfStalled(cam, false, 1, ts)
		<-restarted
	}

	if !cam.ForceWebRTC() {
		t.Error("promoted camera that already delivered WebRTC video should stay on WebRTC")
	}
}

func TestRecordPromotedWebRTCFailure_IgnoresNativeWebRTCCamera(t *testing.T) {
	mgr, _ := newTestManager(t)
	cam := newTUTKCam(t, "bell", "AN_RDB1") // natively WebRTC
	cam.SetForceWebRTC(true)                // even if flag were somehow set

	for range 5 {
		if mgr.recordPromotedWebRTCFailureAt(cam, "webrtc", time.Now()) {
			t.Fatal("natively WebRTC camera must never be demoted")
		}
	}
	if _, p := mgr.streamSourceFor(cam); p != "webrtc" {
		t.Errorf("protocol = %q, want webrtc", p)
	}
}

// A sweep of all ports with no answer is enough to leave TUTK.
func TestRetryIfStalled_FailedPortSweepPromotesAtOnce(t *testing.T) {
	for _, tail := range []string{"port sweep of 192.0.2.7: no discovery reply in 1m0s", "port sweep found nothing recently"} {
		mgr, cam, _ := newFallbackRetryMgr(t, 5)
		cam.Info.Model = "HL_CFL2"
		restarted := make(chan string, 1)
		mgr.OnStreamRestart(func(_ *Camera, reason string) { restarted <- reason })
		now := time.Now()
		cam.recordError("snapshot: wyze: connect failed: discovery timeout; camera is not connected to the TUTK servers; "+tail, now)
		mgr.retryIfStalled(cam, false, 0, now)
		<-restarted
		if !cam.ForceWebRTC() {
			t.Errorf("%s: camera stays on TUTK", tail)
		}
	}
}
