package mqtt

import (
	"context"
	"fmt"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
	"github.com/rs/zerolog"
)

type fakeControl struct {
	spotlight bool
	sirenOn   bool
	sirenHit  bool
	photo     int
	cruiseOn  bool
	cruiseHit bool
	action    string
	degree    string
	ptz       string
	reset     int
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

func testClient(cam *camera.Camera, ctl cameraControl, siren bool) *Client {
	mgr := camera.NewManager(&config.Config{}, nil, nil, zerolog.Nop())
	mgr.InjectCamera(cam.Name(), cam)
	c := NewClient(context.Background(), Config{Topic: "wyze"}, mgr, nil, "", zerolog.Nop())
	c.SetCameraControl(ctl, siren)
	return c
}

func TestApplyTutkSet_SirenGate(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, false)
	c.applyTutkSet("v3", cam, "alarm", "on")
	if ctl.sirenHit {
		t.Fatal("siren fired while SIREN_ENABLED is false")
	}
	c.sirenEnabled = true
	c.applyTutkSet("v3", cam, "alarm", "on")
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

func TestApplyTutkSet_RejectsWebRTC(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "door", Model: "GW_BE1"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, true)
	c.applyTutkSet("door", cam, "spotlight", "on")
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
