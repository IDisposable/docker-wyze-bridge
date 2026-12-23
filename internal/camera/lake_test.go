package camera

import (
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func newLakeCam(name string) *Camera {
	return NewCamera(wyzeapi.CameraInfo{Name: name, Model: "HL_PAN4", MAC: "AABBCCDDEEFF"}, "hd", true, false)
}

func TestStreamSourceFor_Lake(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.BridgePort = 5080
	mgr.cfg.WebRTCProfile = "2k" // for KVS cameras only
	cam := newLakeCam("pan4")

	u, protocol := mgr.streamSourceFor(cam)
	if want := "webrtc:ws://127.0.0.1:5080/internal/wyze/lake/pan4#format=lake"; u != want || protocol != "lake" {
		t.Errorf("source %q (%s), want %q (lake)", u, protocol, want)
	}
	mgr.cfg.LakeLinger = 15 * time.Second
	if got, _ := mgr.streamSourceFor(cam); got != u+"#linger=15" {
		t.Errorf("source with a linger time: %q", got)
	}
	if cam.UsesTUTK() || cam.UsesWebRTC() || lanDialed(protocol) {
		t.Error("a Lake camera counts as TUTK, WebRTC or LAN")
	}
}

func TestSubstreamSource_Lake(t *testing.T) {
	mgr, _ := newTestManager(t)
	cam := newLakeCam("pan4")
	if got := mgr.substreamSource(cam); got != "" {
		t.Errorf("substream %q with SUBSTREAM off", got)
	}
	mgr.cfg.Substream = true
	want := go2rtcmgr.CopySubstreamSource("pan4")
	if mgr.cfg.SubstreamPresets() {
		want = go2rtcmgr.SubstreamSource("pan4", config.WebRTCSubstreamWidth)
	}
	if got := mgr.substreamSource(cam); got != want {
		t.Errorf("substream %q, want %q", got, want)
	}
}

// Lake has no other path, so failed dials must not move the camera to WebRTC.
func TestLakeHasNoFallback(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.TUTKFallbackThreshold = 1
	cam := newLakeCam("pan4")
	_, protocol := mgr.streamSourceFor(cam)
	if mgr.recordRouteFailureAt(cam, protocol, time.Now()) || cam.ForceWebRTC() {
		t.Error("a Lake camera fell back to WebRTC")
	}
}
