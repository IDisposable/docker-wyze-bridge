package camera

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestStopHoldsAcrossARestart(t *testing.T) {
	mgr, _ := newTestManager(t)
	var saved []string
	mgr.OnStoppedChange(func(macs []string) { saved = macs })
	info := wyzeapi.CameraInfo{Name: "porch", Model: "HL_CAM4", MAC: "AABBCCDDEEFF", LanIP: "10.0.0.2"}
	mgr.cameras["porch"] = NewCamera(info, "hd", true, false)
	mgr.StopStream(context.Background(), "porch")
	if !slices.Equal(saved, []string{"AABBCCDDEEFF"}) {
		t.Fatalf("saved %v", saved)
	}

	next, _ := newTestManager(t)
	next.OnStoppedChange(func(macs []string) { saved = macs })
	next.SetSavedStopped(saved)
	cam := NewCamera(info, "hd", true, false)
	next.applyStoppedLocked(cam)
	next.cameras["porch"] = cam
	next.ConnectAll(context.Background())
	if s := cam.GetState(); s != StateOffline {
		t.Fatalf("state after a restart: %v", s)
	}
	next.StartStream(context.Background(), "porch")
	if s := cam.GetState(); s != StateStreaming || len(saved) != 0 {
		t.Errorf("after a start: state %v, saved %v", s, saved)
	}
}

// A power off ends with the bridge, and it does not end a stop that holds.
func TestPowerOffIsNotSaved(t *testing.T) {
	mgr, _ := newTestManager(t)
	var saved []string
	mgr.OnStoppedChange(func(macs []string) { saved = macs })
	cam := NewCamera(wyzeapi.CameraInfo{Name: "porch", Model: "HL_CAM4", MAC: "AABBCCDDEEFF", LanIP: "10.0.0.2"}, "hd", true, false)
	mgr.cameras["porch"] = cam
	ctx := context.Background()
	mgr.PowerOffStream(ctx, "porch")
	if len(saved) != 0 || !cam.streams.stopped.Load() || cam.GetState() != StateOffline {
		t.Errorf("power off: saved %v, stopped %v, state %v", saved, cam.streams.stopped.Load(), cam.GetState())
	}
	mgr.StopStream(ctx, "porch")
	mgr.PowerOffStream(ctx, "porch")
	if len(saved) != 1 {
		t.Errorf("power off after a stop: saved %v", saved)
	}
}

func TestSavedStopMatchesTheCamera(t *testing.T) {
	mgr, _ := newTestManager(t)
	var saved []string
	mgr.OnStoppedChange(func(macs []string) { saved = macs })
	cam := NewCamera(wyzeapi.CameraInfo{Name: "porch", Model: "HL_CAM4", MAC: "AABBCCDDEEFF", LanIP: "10.0.0.2"}, "hd", true, false)
	mgr.cameras["porch"] = cam
	ctx := context.Background()
	for range 50 {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); mgr.StopStream(ctx, "porch") }()
		go func() { defer wg.Done(); mgr.StartStream(ctx, "porch") }()
		wg.Wait()
		if stopped := cam.streams.stopped.Load(); stopped != (len(saved) == 1) {
			t.Fatalf("stopped %v, saved %v", stopped, saved)
		}
	}
}

func TestAutoWake(t *testing.T) {
	mgr, _ := newTestManager(t)
	on := true
	mgr.cfg.CamOverrides["BELL2"] = config.CamOverride{AutoWake: &on}
	for name, tc := range map[string]struct {
		model string
		want  bool
	}{"v4": {"HL_CAM4", true}, "bell": {"GW_DBD", false}, "bell2": {"GW_DBD", true}} {
		cam := NewCamera(wyzeapi.CameraInfo{Name: name, Model: tc.model}, "hd", true, false)
		if got := mgr.AutoWake(cam); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// The source of a Gwell camera follows the audio setting, and a stop ends its
// P2P session.
func TestGwellSource(t *testing.T) {
	rec, client := newStreamRecorder(t)
	mgr, _ := newTestManager(t)
	mgr.SetGo2RTCAPI(client)
	cam := newDuo(mgr)
	stopped := ""
	mgr.SetGwellStop(func(_ context.Context, mac string) error {
		stopped = mac
		return nil
	})
	ctx := context.Background()
	for on, suffix := range map[bool]string{true: "/stream/AABBCCDDEEFF", false: "/stream/AABBCCDDEEFF?audio=false"} {
		cam.SetAudioOn(on)
		mgr.registerStream(ctx, client, cam)
		rec.mu.Lock()
		src := rec.put["yard"]
		rec.mu.Unlock()
		if !strings.HasSuffix(src, suffix) {
			t.Errorf("audio %v: source %s", on, src)
		}
	}
	mgr.StopStream(ctx, "yard")
	if stopped != "AABBCCDDEEFF" {
		t.Errorf("stopped %q", stopped)
	}
}

// A start before go2rtc is up must not be lost.
func TestStartBeforeGo2RTC(t *testing.T) {
	mgr, _ := newTestManager(t)
	client := mgr.go2rtcClient()
	mgr.SetGo2RTCAPI(nil)
	cam := NewCamera(wyzeapi.CameraInfo{Name: "porch", Model: "HL_CAM4", MAC: "AABBCCDDEEFF", LanIP: "10.0.0.2"}, "hd", true, false)
	mgr.cameras["porch"] = cam
	ctx := context.Background()
	mgr.StartStream(ctx, "porch")
	mgr.SetGo2RTCAPI(client)
	mgr.ConnectAll(ctx)
	if s := cam.GetState(); s != StateStreaming {
		t.Errorf("state %v", s)
	}
}
