package mqtt

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
	"github.com/rs/zerolog"
)

type fakeControl struct {
	spotlight   bool
	sirenOn     bool
	sirenHit    bool
	photo       int
	cruiseOn    bool
	cruiseHit   bool
	action      string
	degree      string
	ptz         string
	reset       int
	nightVision wyzectl.NightVisionMode
}

func (f *fakeControl) SetSpotlight(_ context.Context, _ string, on bool) error {
	f.spotlight = on
	return nil
}
func (f *fakeControl) SetSiren(_ context.Context, _ string, on bool) error {
	f.sirenHit = true
	f.sirenOn = on
	return nil
}
func (f *fakeControl) TakePhoto(context.Context, string) error {
	f.photo++
	return nil
}
func (f *fakeControl) RotateByAction(_ context.Context, _ string, dir wyzectl.RotationDirection, speed uint8) error {
	f.action = fmt.Sprintf("%d:%d", dir, speed)
	return nil
}
func (f *fakeControl) RotateByDegree(_ context.Context, _ string, h, v int16, speed uint8) error {
	f.degree = fmt.Sprintf("%d,%d,%d", h, v, speed)
	return nil
}
func (f *fakeControl) SetPTZPosition(_ context.Context, _ string, v uint8, h uint16) error {
	f.ptz = fmt.Sprintf("%d,%d", v, h)
	return nil
}
func (f *fakeControl) ResetRotation(context.Context, string) error {
	f.reset++
	return nil
}
func (f *fakeControl) SetPanCruise(_ context.Context, _ string, on bool) error {
	f.cruiseHit = true
	f.cruiseOn = on
	return nil
}
func (f *fakeControl) SetMotionTracking(context.Context, string, bool) error { return nil }
func (f *fakeControl) SetNightVision(_ context.Context, _ string, m wyzectl.NightVisionMode) error {
	f.nightVision = m
	return nil
}
func (f *fakeControl) SetIRLED(context.Context, string, bool) error          { return nil }
func (f *fakeControl) SetHorizontalFlip(context.Context, string, bool) error { return nil }
func (f *fakeControl) SetVerticalFlip(context.Context, string, bool) error   { return nil }

// settle waits until the commands queued so far for cam have run.
func settle(t *testing.T, c *Client, cam string) {
	t.Helper()
	done := make(chan struct{})
	c.runOrdered(cam, func() { close(done) })
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("camera queue did not drain")
	}
}

func testClient(cam *camera.Camera, ctl cameraControl, siren bool) *Client {
	mgr := camera.NewManager(&config.Config{}, nil, nil, zerolog.Nop())
	mgr.InjectCamera(cam.Name(), cam)
	c := NewClient(context.Background(), Config{Topic: "wyze"}, mgr, nil, "", zerolog.Nop())
	c.SetCameraControl(ctl, siren)
	return c
}

func TestDispatchSet_SirenGate(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, false)
	c.dispatchSet("v3", "alarm", "on")
	settle(t, c, "v3")
	if ctl.sirenHit {
		t.Fatal("siren fired while SIREN_ENABLED is false")
	}
	c.sirenEnabled = true
	c.dispatchSet("v3", "alarm", "on")
	settle(t, c, "v3")
	if !ctl.sirenHit || !ctl.sirenOn {
		t.Fatal("siren did not fire")
	}
}

func TestApplyTutkSet_PanAndPhoto(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "pan", Model: "HL_PAN3"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, false)
	c.applyTutkSet("pan", cam, "take_photo", "")
	c.applyTutkSet("pan", cam, "rotary_action", "left,40")
	c.applyTutkSet("pan", cam, "rotary_degree", "10,-5,30")
	c.applyTutkSet("pan", cam, "ptz_position", "20,175")
	c.applyTutkSet("pan", cam, "reset_rotation", "")
	c.applyTutkSet("pan", cam, "pan_cruise", "on")
	if ctl.photo != 1 || ctl.action != "1:40" || ctl.degree != "10,-5,30" || ctl.ptz != "20,175" || ctl.reset != 1 {
		t.Fatalf("ctl = %+v", ctl)
	}
	if !ctl.cruiseHit || !ctl.cruiseOn {
		t.Fatal("cruise not set")
	}
}

func TestApplyTutkSet_RejectsNonTUTK(t *testing.T) {
	for _, tt := range []struct {
		name        string
		model       string
		forceWebRTC bool
	}{
		{name: "native WebRTC", model: "GW_BE1"},
		{name: "Gwell P2P", model: "GW_GC1"},
		{name: "fallback to WebRTC", model: "HL_PAN3", forceWebRTC: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "cam", Model: tt.model}, "hd", true, false)
			cam.SetForceWebRTC(tt.forceWebRTC)
			ctl := &fakeControl{}
			c := testClient(cam, ctl, false)
			c.applyTutkSet("cam", cam, "take_photo", "")
			if ctl.photo != 0 {
				t.Fatal("take_photo sent without TUTK routing")
			}
		})
	}
}

func TestDispatchSet_NoLocalForWebRTC(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "door", Model: "GW_BE1"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, true)
	c.dispatchSet("door", "spotlight", "on")
	settle(t, c, "door")
	if ctl.spotlight {
		t.Fatal("spotlight sent to a WebRTC camera")
	}
}

func TestParseRotaryAction(t *testing.T) {
	dir, speed, ok := parseRotaryAction("up")
	if !ok || dir != wyzectl.RotationUp || speed != 50 {
		t.Fatalf("up = %v %d %v", dir, speed, ok)
	}
	if _, _, ok := parseRotaryAction("spin"); ok {
		t.Fatal("spin should fail")
	}
}

func TestDispatchSet_NightVisionGoesLocal(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, false)
	c.dispatchSet("v3", "night_vision", "auto")
	settle(t, c, "v3")
	if ctl.nightVision != wyzectl.NightVisionAuto {
		t.Fatalf("night vision = %d, want auto over the local session", ctl.nightVision)
	}
}
