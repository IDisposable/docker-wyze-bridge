package camera

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// All stream registration goes through go2rtc's HTTP API (AddStream).
// Source URL depends on protocol:
//   - TUTK: wyze://, go2rtc dials the camera directly.
//   - Gwell P2P (LAN-direct, OG, Window Cam): gwell-proxy's MPEG-TS
//     stream, http://127.0.0.1:<GWELL_PORT>/stream/<MAC>.
//   - WebRTC (AN_RDB1):
//     webrtc:...#format=wyze, go2rtc's native handler runs the KVS
//     signaling itself.
// When GWELL_ENABLED=false, Gwell cameras are filtered out in Discover
// so they never enter the registry.

func TestManager_GwellP2PCamera_PullsFromGwellProxy(t *testing.T) {
	mgr, go2rtcAPI := newTestManager(t)
	mgr.cfg.GwellEnabled = true
	mgr.cfg.GwellPort = 5099

	cam := NewCamera(wyzeapi.CameraInfo{
		Name:  "window_cam",
		MAC:   "GW_WC_AABBCCDDEE01",
		Model: "GW_WC",
		LanIP: "10.0.0.7",
	}, "hd", true, false)
	mgr.cameras["window_cam"] = cam

	mgr.connectCamera(context.Background(), cam)

	if cam.GetState() != StateStreaming {
		t.Errorf("state = %v, want Streaming", cam.GetState())
	}
	streams, _ := go2rtcAPI.ListStreams(context.Background())
	if _, has := streams["window_cam"]; !has {
		t.Error("Gwell P2P camera was not added to go2rtc")
	}
	url, protocol := mgr.streamSourceFor(cam)
	if want := "http://127.0.0.1:5099/stream/GW_WC_AABBCCDDEE01"; url != want || protocol != "gwell" {
		t.Errorf("source = %q (%s), want %q (gwell)", url, protocol, want)
	}
}

func TestManager_OGCamera_UsesGwell(t *testing.T) {
	// OG (GW_GC1) streams over gwell-proxy, even with no LAN IP from
	// the cloud: gwell-proxy finds it through the shim.
	mgr, go2rtcAPI := newTestManager(t)
	mgr.cfg.GwellEnabled = true

	cam := NewCamera(wyzeapi.CameraInfo{
		Name:  "og_cam",
		MAC:   "AABBCCDDEE03",
		Model: "GW_GC1",
		LanIP: "",
	}, "hd", true, false)
	mgr.cameras["og_cam"] = cam

	mgr.connectCamera(context.Background(), cam)

	if cam.GetState() != StateStreaming {
		t.Errorf("state = %v, want Streaming (OG on Gwell)", cam.GetState())
	}
	url, protocol := mgr.streamSourceFor(cam)
	if want := "http://127.0.0.1:5081/stream/AABBCCDDEE03"; url != want || protocol != "gwell" {
		t.Errorf("source = %q (%s), want %q (gwell, default port)", url, protocol, want)
	}
	streams, _ := go2rtcAPI.ListStreams(context.Background())
	if _, has := streams["og_cam"]; !has {
		t.Error("OG camera was not added to go2rtc")
	}
}

func TestManager_GwellWebRTCCamera_UsesWyzeFormatSource(t *testing.T) {
	mgr, go2rtcAPI := newTestManager(t)
	mgr.cfg.GwellEnabled = true

	cam := NewCamera(wyzeapi.CameraInfo{
		Name:  "front_door",
		MAC:   "AABBCCDDEE02",
		Model: "AN_RDB1", // doorbell lineage, WebRTC
	}, "hd", true, false)
	mgr.cameras["front_door"] = cam

	mgr.connectCamera(context.Background(), cam)

	if cam.GetState() != StateStreaming {
		t.Errorf("state = %v, want Streaming", cam.GetState())
	}
	streams, _ := go2rtcAPI.ListStreams(context.Background())
	if _, has := streams["front_door"]; !has {
		t.Error("WebRTC Gwell camera should have been registered via AddStream")
	}
}

func TestManager_TUTKCamera_UsesAddStream(t *testing.T) {
	mgr, go2rtcAPI := newTestManager(t)
	mgr.cfg.GwellEnabled = true // shouldn't matter for TUTK path

	cam := NewCamera(wyzeapi.CameraInfo{
		Name:  "v3_cam",
		LanIP: "10.0.0.5",
		P2PID: "UID",
		ENR:   "enr",
		MAC:   "AA",
		Model: "WYZE_CAKP2JFUS",
		DTLS:  true,
	}, "hd", true, false)
	mgr.cameras["v3_cam"] = cam

	mgr.connectCamera(context.Background(), cam)

	if cam.GetState() != StateStreaming {
		t.Errorf("state = %v, want Streaming", cam.GetState())
	}
	streams, _ := go2rtcAPI.ListStreams(context.Background())
	if _, has := streams["v3_cam"]; !has {
		t.Error("TUTK camera should have been AddStream'd to go2rtc")
	}
}

func TestManager_Discover_GwellFilter(t *testing.T) {
	cameras := []wyzeapi.CameraInfo{
		{Nickname: "OG", Model: "GW_GC1", MAC: "A0"},
		{Nickname: "Duo", Model: "GW_DUO", MAC: "A4"},
		{Nickname: "V3", Model: "WYZE_CAKP2JFUS", MAC: "A1"},
		{Nickname: "WindowCam", Model: "GW_WC", MAC: "A2"},
		{Nickname: "Door", Model: "GW_BE1", MAC: "A3"},
	}

	models := func(on bool) (out []string) {
		mgr, _ := newTestManager(t)
		mgr.cfg.GwellEnabled = on
		for _, c := range mgr.supportedCameras(cameras) {
			out = append(out, c.Model)
		}
		return out
	}
	// Without gwell-proxy a camera with a WebRTC route uses that.
	if got, want := models(false), []string{"GW_DUO", "WYZE_CAKP2JFUS", "GW_WC", "GW_BE1"}; !slices.Equal(got, want) {
		t.Errorf("GWELL_ENABLED=false: %v, want %v", got, want)
	}
	if got := models(true); len(got) != len(cameras) {
		t.Errorf("GWELL_ENABLED=true: %v, want all", got)
	}
}

// The reason of gwell-proxy is on the page until video comes, also when go2rtc
// reports the same outage later, and it does not count as a failed dial.
func TestRecordGwellError(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.GwellEnabled = true
	add := func(name, mac, model string) *Camera {
		cam := NewCamera(wyzeapi.CameraInfo{Name: name, MAC: mac, Model: model}, "hd", true, false)
		cam.SetState(StateStreaming)
		mgr.cameras[name] = cam
		return cam
	}
	og := add("og_cam", "AABBCCDDEE03", "GW_GC1")
	v3 := add("v3_cam", "AABBCCDDEE04", "WYZE_CAKP2JFUS")
	var errs, changes []string
	mgr.OnStreamError(func(c *Camera, msg string) { errs = append(errs, c.Name()+": "+msg) })
	mgr.OnVideoChange(func(c *Camera, old, cur Video) { changes = append(changes, c.Name()+":"+cur.String()) })

	at := time.Now().Add(-time.Minute)
	mgr.RecordGwellError("AABBCCDDEE03", "no answer", at)
	mgr.RecordGwellError("AABBCCDDEE04", "not a Gwell camera", at)
	mgr.RecordGwellError("AABBCCDDEE05", "not known", at)
	if !slices.Equal(errs, []string{"og_cam: gwell: no answer"}) || !slices.Equal(changes, []string{"og_cam:no_video"}) {
		t.Errorf("errs = %q, changes = %q", errs, changes)
	}
	if got := v3.Snapshot().LastError; got != "" {
		t.Errorf("v3 error = %q", got)
	}
	snap := og.Snapshot()
	if snap.LastError != "gwell: no answer" || !snap.LastErrorAt.Equal(at) || snap.ErrorCount != 0 {
		t.Errorf("snapshot = %q at %v, %d errors", snap.LastError, snap.LastErrorAt, snap.ErrorCount)
	}

	mgr.RecordStreamError(context.Background(), "og_cam", "i/o timeout")
	if got := og.Snapshot().LastError; got != "gwell: no answer" {
		t.Errorf("same outage: error = %q", got)
	}
	if !og.freshConnectError(time.Now()) {
		t.Error("the go2rtc error must still drive the retries")
	}

	og.observeFlow(true, 1, 1000, time.Now())
	mgr.RecordStreamError(context.Background(), "og_cam", "EOF")
	if got := og.StatusJSON()["last_error"]; got != "EOF" {
		t.Errorf("after video: error = %q", got)
	}
}
