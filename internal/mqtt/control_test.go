package mqtt

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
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
	action      string
	degree      string
	ptz         string
	reset       int
	nightVision wyzectl.NightVisionMode
	settings    []string
	points      []wyzectl.CruisePoint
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
func (f *fakeControl) Step(_ context.Context, _ string, dir wyzectl.RotationDirection, deg int) error {
	f.action = fmt.Sprintf("step %d:%d", dir, deg)
	return nil
}
func (f *fakeControl) ResetRotation(context.Context, string) error {
	f.reset++
	return nil
}
func (f *fakeControl) SetPanCruise(_ context.Context, cam string, on bool) error {
	f.settings = append(f.settings, fmt.Sprintf("%s:pan_cruise=%v", cam, on))
	return nil
}
func (f *fakeControl) GetCruisePoints(context.Context, string) ([]wyzectl.CruisePoint, error) {
	return []wyzectl.CruisePoint{{Vertical: 10, Horizontal: 90}, {Vertical: 20, Horizontal: 270}}, nil
}
func (f *fakeControl) SetCruisePoints(_ context.Context, _ string, points []wyzectl.CruisePoint) error {
	f.points = points
	return nil
}
func (f *fakeControl) SetMotionTracking(_ context.Context, cam string, on bool) error {
	f.settings = append(f.settings, fmt.Sprintf("%s:motion_tracking=%v", cam, on))
	return nil
}
func (f *fakeControl) SetSwitch(_ context.Context, cam, name string, on bool) error {
	f.settings = append(f.settings, fmt.Sprintf("%s:%s=%v", cam, name, on))
	return nil
}
func (f *fakeControl) SetPercent(_ context.Context, cam, name string, v int) error {
	f.settings = append(f.settings, fmt.Sprintf("%s:%s=%d", cam, name, v))
	return nil
}
func (f *fakeControl) SetLight(context.Context, string, wyzectl.LightInfo) error { return nil }
func (f *fakeControl) SetNightVision(_ context.Context, _ string, m wyzectl.NightVisionMode) error {
	f.nightVision = m
	return nil
}
func (f *fakeControl) SetIRLED(context.Context, string, bool) error { return nil }
func (f *fakeControl) SetIRRange(_ context.Context, cam string, r wyzectl.IRRange) error {
	f.settings = append(f.settings, fmt.Sprintf("%s:ir_range=%s", cam, r))
	return nil
}
func (f *fakeControl) SetNightTrigger(_ context.Context, cam string, v wyzectl.NightTrigger) error {
	f.settings = append(f.settings, fmt.Sprintf("%s:night_trigger=%s", cam, v))
	return nil
}
func (f *fakeControl) SetHorizontalFlip(context.Context, string, bool) error { return nil }
func (f *fakeControl) SetVerticalFlip(context.Context, string, bool) error   { return nil }
func (f *fakeControl) SetStatusLight(_ context.Context, cam string, on bool) error {
	f.settings = append(f.settings, fmt.Sprintf("%s:status_light=%t", cam, on))
	return nil
}
func (f *fakeControl) SetMotionDetection(_ context.Context, cam string, on bool) error {
	f.settings = append(f.settings, fmt.Sprintf("%s:motion_detection=%t", cam, on))
	return nil
}
func (f *fakeControl) SetMotionTagging(_ context.Context, cam string, on bool) error {
	f.settings = append(f.settings, fmt.Sprintf("%s:motion_tagging=%t", cam, on))
	return nil
}
func (f *fakeControl) SetBitrate(_ context.Context, cam string, kbps int) error {
	f.settings = append(f.settings, fmt.Sprintf("%s:bitrate=%d", cam, kbps))
	return nil
}
func (f *fakeControl) SetFPS(_ context.Context, cam string, fps int) error {
	f.settings = append(f.settings, fmt.Sprintf("%s:fps=%d", cam, fps))
	return nil
}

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
	c.holdDiscovery.Store(false)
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
	if ctl.photo != 1 || ctl.action != "1:40" || ctl.degree != "10,-5,30" || ctl.ptz != "20,175" || ctl.reset != 1 {
		t.Fatalf("ctl = %+v", ctl)
	}
	c.applyTutkSet("pan", cam, "rotary_step", "up")
	c.applyTutkSet("pan", cam, "rotary_step", "stop")
	if ctl.action != "step 3:15" {
		t.Errorf("rotary_step: %s", ctl.action)
	}
}

type readGwell struct{ nopGwell }

func (readGwell) Settings(context.Context, string) (map[string]int, error) {
	return map[string]int{"night_vision": 2, "status_light": 1, "motion_sensitivity": 40, "wdr": 1}, nil
}

func TestGetGwellSettings(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "bell", Model: "GW_DBD"}, "hd", true, false)
	c := testClient(cam, &fakeControl{}, false)
	c.gwell = readGwell{}
	got := capture(c)
	c.handleGetCommand("bell", "status_light")
	want := map[string]string{"wyze/bell/night_vision": "on", "wyze/bell/status_light": "on", "wyze/bell/motion_sensitivity": "40"}
	for deadline := time.Now().Add(5 * time.Second); len(got()) < len(want) && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if g := got(); !maps.Equal(g, want) {
		t.Errorf("published %v, want %v", g, want)
	}

	// A value that was read just after a set can be the old one.
	c.connected = true
	c.noteCloudSet("bell")
	c.PublishSettings("bell", map[string]string{"status_light": "off"})
	if g := got(); g["wyze/bell/status_light"] != "on" {
		t.Errorf("published %v", g)
	}
	c.cloudSets.Delete("bell")
	c.PublishSettings("bell", map[string]string{"status_light": "off", "notifications": "on"})
	if g := got(); g["wyze/bell/status_light"] != "off" || g["wyze/bell/notifications"] != "on" {
		t.Errorf("published %v", g)
	}
}

func TestApplyTutkSet_CruisePoints(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "pan", Model: "HL_PAN3"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, false)

	// Point 2 moves to the second stored position.
	c.applyTutkSet("pan", cam, "cruise_point", "2")
	if ctl.ptz != "20,270" {
		t.Fatalf("ptz = %q, want 20,270", ctl.ptz)
	}
	// A point the camera does not store, or a bad payload, sends nothing.
	ctl.ptz = ""
	for _, raw := range []string{"3", "0", "x"} {
		c.applyTutkSet("pan", cam, "cruise_point", raw)
	}
	if ctl.ptz != "" {
		t.Fatalf("ptz = %q, want no move", ctl.ptz)
	}

	c.applyTutkSet("pan", cam, "cruise_points", `[{"vertical":5,"horizontal":180,"time":15}]`)
	if len(ctl.points) != 1 || ctl.points[0] != (wyzectl.CruisePoint{Vertical: 5, Horizontal: 180, Time: 15}) {
		t.Fatalf("points = %+v", ctl.points)
	}
	ctl.points = nil
	c.applyTutkSet("pan", cam, "cruise_points", "not json")
	if ctl.points != nil {
		t.Fatalf("bad JSON stored %+v", ctl.points)
	}
}

func TestApplyTutkSet_RejectsNonTUTK(t *testing.T) {
	for _, tt := range []struct {
		name        string
		model       string
		forceWebRTC bool
	}{
		{name: "native WebRTC", model: "AN_RDB1"},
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
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "door", Model: "AN_RDB1"}, "hd", true, false)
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

func TestDispatchSet_LocalCameraSettings(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, false)
	var published []string
	c.publishHook = func(topic, payload string, _ bool) {
		published = append(published, topic+"="+payload)
	}

	for _, command := range [][2]string{
		{"status_light", "1"},
		{"motion_tagging", "2"},
		{"bitrate", "800"},
		{"fps", "25"},
	} {
		c.dispatchSet("v3", command[0], command[1])
	}
	settle(t, c, "v3")

	wantSettings := []string{
		"v3:status_light=true",
		"v3:motion_tagging=false",
		"v3:bitrate=800",
		"v3:fps=25",
	}
	if fmt.Sprint(ctl.settings) != fmt.Sprint(wantSettings) {
		t.Errorf("settings = %v, want %v", ctl.settings, wantSettings)
	}
	wantPublished := []string{
		"wyze/v3/status_light=on",
		"wyze/v3/motion_tagging=off",
		"wyze/v3/bitrate=800",
		"wyze/v3/fps=25",
	}
	if fmt.Sprint(published) != fmt.Sprint(wantPublished) {
		t.Errorf("published = %v, want %v", published, wantPublished)
	}

	c.dispatchSet("v3", "bitrate", "1001")
	settle(t, c, "v3")
	if len(ctl.settings) != len(wantSettings) {
		t.Errorf("invalid bitrate was sent: %v", ctl.settings)
	}
}

type fakeLakeControl struct{ calls []string }

func (f *fakeLakeControl) Step(_ context.Context, cam string, dir wyzectl.RotationDirection, deg int) error {
	f.calls = append(f.calls, fmt.Sprintf("%s step %d %d", cam, dir, deg))
	return nil
}

func (f *fakeLakeControl) Home(_ context.Context, cam string, info wyzeapi.CameraInfo) error {
	f.calls = append(f.calls, fmt.Sprintf("%s %s home", cam, info.Model))
	return nil
}

func (f *fakeLakeControl) GoToPoint(_ context.Context, cam string, info wyzeapi.CameraInfo, n int) error {
	if n > 2 {
		return errors.New("no such waypoint")
	}
	f.calls = append(f.calls, fmt.Sprintf("%s %s point %d", cam, info.Model, n))
	return nil
}

func (f *fakeLakeControl) SetSiren(_ context.Context, cam string, on bool) error {
	f.calls = append(f.calls, fmt.Sprintf("%s siren %t", cam, on))
	return nil
}

func (f *fakeLakeControl) SetLight(_ context.Context, cam, property string, on bool) error {
	f.calls = append(f.calls, fmt.Sprintf("%s %s %t", cam, property, on))
	return nil
}

// The Lake control reaches the siren in either order of the two setters.
func TestLakeSiren(t *testing.T) {
	for _, lakeFirst := range []bool{true, false} {
		cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "bulb", MAC: "AABB", Model: "HL_BCP"}, "hd", true, false)
		ctl := &fakeControl{}
		c := testClient(cam, ctl, true)
		published := map[string]string{}
		c.publishHook = func(topic, payload string, _ bool) { published[topic] = payload }
		l := &fakeLakeControl{}
		c.SetLakeControl(l)
		if lakeFirst {
			c.SetCameraControl(ctl, true)
		}
		c.dispatchSet("bulb", "alarm", "on")
		settle(t, c, "bulb")
		if !slices.Equal(l.calls, []string{"bulb siren true"}) || published["wyze/bulb/alarm"] != "on" {
			t.Errorf("lake first %v: calls %v, published %v", lakeFirst, l.calls, published)
		}
	}
}

func TestLakePanCommands(t *testing.T) {
	c, published := recordingClient()
	l := &fakeLakeControl{}
	c.SetLakeControl(l)
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "pan", MAC: "AABB", Model: "HL_PAN4"}, "hd", true, false)
	for _, cmd := range [][2]string{
		{"rotary_action", "left,40"}, {"rotary_action", "sideways"},
		{"cruise_point", "2"}, {"cruise_point", "3"}, {"cruise_point", "x"},
		{"ptz_position", "20,175"}, {"reset_rotation", ""},
	} {
		c.applyTutkSet("pan", cam, cmd[0], cmd[1])
	}
	want := []string{"pan step 1 15", "pan HL_PAN4 point 2", "pan HL_PAN4 home"}
	if !slices.Equal(l.calls, want) {
		t.Errorf("calls %v, want %v", l.calls, want)
	}
	if len(published) != 1 || published["wyze/pan/cruise_point"] != "2" {
		t.Errorf("published %v", published)
	}

	c.PublishDiscovery(cam)
	if published["homeassistant/select/AABB_cruise_point/config"] == "" {
		t.Error("no cruise point select")
	}
	if published["homeassistant/button/AABB_reset_rotation/config"] == "" {
		t.Error("no home button")
	}
	if published["homeassistant/switch/AABB_pan_cruise/config"] == "" || published["homeassistant/number/AABB_pan_speed/config"] == "" {
		t.Error("no pan cruise switch or motor speed")
	}
}

type fakeGwellControl struct {
	camcmd.Gwell
	fakeLakeControl
}

func (f *fakeGwellControl) SetNightVision(context.Context, string, int, wyzectl.NightVisionMode) error {
	return nil
}

func TestGwellPanCommands(t *testing.T) {
	c, published := recordingClient()
	c.camMgr = camera.NewManager(&config.Config{}, nil, nil, zerolog.Nop())
	g := &fakeGwellControl{}
	c.SetGwellControl(g)
	pan := camera.NewCamera(wyzeapi.CameraInfo{Name: "pan", MAC: "GW_PANOG_AABB", Model: "GW_PANOG"}, "hd", true, false)
	og := camera.NewCamera(wyzeapi.CameraInfo{Name: "og", MAC: "GW_GC1_AABB", Model: "GW_GC1"}, "hd", true, false)
	webrtc := camera.NewCamera(wyzeapi.CameraInfo{Name: "duo", MAC: "GW_DUO_AABB", Model: "GW_DUO"}, "hd", true, false)
	webrtc.SetForceWebRTC(true)
	for _, cmd := range [][2]string{
		{"rotary_action", "up,40"}, {"rotary_action", "sideways"}, {"rotary_step", "right"},
		{"cruise_point", "2"}, {"ptz_position", "20,175"}, {"reset_rotation", ""},
	} {
		c.applyTutkSet("pan", pan, cmd[0], cmd[1])
	}
	c.applyTutkSet("og", og, "rotary_action", "left")
	c.applyTutkSet("duo", webrtc, "rotary_action", "left")
	if want := []string{"GW_PANOG_AABB step 3 15", "GW_PANOG_AABB step 2 15", "GW_PANOG_AABB GW_PANOG point 2", "GW_PANOG_AABB GW_PANOG home"}; !slices.Equal(g.calls, want) {
		t.Errorf("calls %v, want %v", g.calls, want)
	}
	if len(published) != 1 || published["wyze/pan/cruise_point"] != "2" {
		t.Errorf("published %v", published)
	}

	for cam, want := range map[*camera.Camera]bool{pan: true, og: false, webrtc: false} {
		c.PublishDiscovery(cam)
		mac := cam.GetInfo().MAC
		for _, topic := range []string{"select/" + mac + "_cruise_point", "button/" + mac + "_reset_rotation", "button/" + mac + "_step_left"} {
			if got := published["homeassistant/"+topic+"/config"] != ""; got != want {
				t.Errorf("%s: %v, want %v", topic, got, want)
			}
		}
	}
}
