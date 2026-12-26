package camera

import (
	"context"
	"slices"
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
