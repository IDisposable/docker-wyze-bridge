package camcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

type fakeLocal struct {
	calls []string
	fail  error
}

func (f *fakeLocal) hit(s string) error {
	f.calls = append(f.calls, s)
	return f.fail
}
func (f *fakeLocal) SetNightVision(_ context.Context, cam string, m wyzectl.NightVisionMode) error {
	return f.hit(fmt.Sprintf("%s:night_vision=%d", cam, m))
}
func (f *fakeLocal) SetIRLED(_ context.Context, cam string, on bool) error {
	return f.hit(fmt.Sprintf("%s:irled=%v", cam, on))
}
func (f *fakeLocal) SetNightTrigger(_ context.Context, cam string, v wyzectl.NightTrigger) error {
	return f.hit(fmt.Sprintf("%s:night_trigger=%s", cam, v))
}
func (f *fakeLocal) SetIRRange(_ context.Context, cam string, r wyzectl.IRRange) error {
	return f.hit(fmt.Sprintf("%s:ir_range=%s", cam, r))
}
func (f *fakeLocal) SetHorizontalFlip(_ context.Context, cam string, on bool) error {
	return f.hit(fmt.Sprintf("%s:hor_flip=%v", cam, on))
}
func (f *fakeLocal) SetVerticalFlip(_ context.Context, cam string, on bool) error {
	return f.hit(fmt.Sprintf("%s:ver_flip=%v", cam, on))
}
func (f *fakeLocal) SetSpotlight(_ context.Context, cam string, on bool) error {
	return f.hit(fmt.Sprintf("%s:spotlight=%v", cam, on))
}
func (f *fakeLocal) SetMotionTracking(_ context.Context, cam string, on bool) error {
	return f.hit(fmt.Sprintf("%s:motion_tracking=%v", cam, on))
}
func (f *fakeLocal) SetPanCruise(_ context.Context, cam string, on bool) error {
	return f.hit(fmt.Sprintf("%s:pan_cruise=%v", cam, on))
}
func (f *fakeLocal) SetSwitch(_ context.Context, cam, name string, on bool) error {
	return f.hit(fmt.Sprintf("%s:%s=%v", cam, name, on))
}
func (f *fakeLocal) SetPercent(_ context.Context, cam, name string, v int) error {
	return f.hit(fmt.Sprintf("%s:%s=%d", cam, name, v))
}
func (f *fakeLocal) SetLight(_ context.Context, cam string, info wyzectl.LightInfo) error {
	b, err := json.Marshal(info)
	if err != nil {
		return err
	}
	return f.hit(fmt.Sprintf("%s:light=%s", cam, b))
}
func (f *fakeLocal) SetSiren(_ context.Context, cam string, on bool) error {
	return f.hit(fmt.Sprintf("%s:siren=%v", cam, on))
}
func (f *fakeLocal) SetStatusLight(_ context.Context, cam string, on bool) error {
	return f.hit(fmt.Sprintf("%s:status_light=%v", cam, on))
}
func (f *fakeLocal) SetMotionDetection(_ context.Context, cam string, on bool) error {
	return f.hit(fmt.Sprintf("%s:motion_detection=%v", cam, on))
}
func (f *fakeLocal) SetMotionTagging(_ context.Context, cam string, on bool) error {
	return f.hit(fmt.Sprintf("%s:motion_tagging=%v", cam, on))
}
func (f *fakeLocal) SetBitrate(_ context.Context, cam string, kbps int) error {
	return f.hit(fmt.Sprintf("%s:bitrate=%d", cam, kbps))
}
func (f *fakeLocal) SetFPS(_ context.Context, cam string, fps int) error {
	return f.hit(fmt.Sprintf("%s:fps=%d", cam, fps))
}

type fakeCloud struct {
	calls []string
	fail  error
}

func (f *fakeCloud) SetProperty(_ wyzeapi.CameraInfo, pid, pvalue string) error {
	f.calls = append(f.calls, pid+"="+pvalue)
	return f.fail
}
func (f *fakeCloud) RunAction(_ wyzeapi.CameraInfo, action string) error {
	f.calls = append(f.calls, action)
	return f.fail
}

func (f *fakeCloud) SetDeviceSetting(_ wyzeapi.CameraInfo, name, value string) error {
	f.calls = append(f.calls, name+"="+value)
	return f.fail
}

func (f *fakeCloud) MoveGarageDoor(cam wyzeapi.CameraInfo, open bool) error {
	if !cam.HasGarageDoor() {
		return wyzeapi.ErrNotSupported
	}
	f.calls = append(f.calls, fmt.Sprintf("door open=%v", open))
	return f.fail
}

func TestGarageDoor(t *testing.T) {
	cloud := &fakeCloud{}
	s := &Sender{Cloud: cloud}
	door := Target{Name: "garage", Info: wyzeapi.CameraInfo{Model: "WYZE_CAKP2JFUS", Dongle: "HL_CGDC"}, TUTK: true}
	for raw, want := range map[string]string{"open": "opening", " CLOSE ": "closing"} {
		if got, err := send(t, s, door, "garage_door", raw); err != nil || !slices.Equal(got, []string{want}) {
			t.Errorf("%q: published %v, %v", raw, got, err)
		}
	}
	slices.Sort(cloud.calls)
	if !slices.Equal(cloud.calls, []string{"door open=false", "door open=true"}) {
		t.Errorf("calls %v", cloud.calls)
	}
	for _, raw := range []string{"stop", "on", "1", ""} {
		if _, err := send(t, s, door, "garage_door", raw); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", raw, err)
		}
	}
	if _, err := send(t, s, tutk, "garage_door", "open"); !errors.Is(err, ErrNoRoute) {
		t.Errorf("no controller: %v", err)
	}
	cloud.fail = wyzeapi.ErrGarageMoving
	if got, err := send(t, s, door, "garage_door", "open"); !errors.Is(err, wyzeapi.ErrGarageMoving) || got != nil {
		t.Errorf("moving: published %v, %v", got, err)
	}
	if p := (Paths{Info: door.Info, TUTK: true}); p.Has("garage_door") {
		t.Error("the door needs the cloud")
	}
	if !(Paths{Info: door.Info, Cloud: true}).Has("garage_door") {
		t.Error("no garage_door")
	}
}

func send(t *testing.T, s *Sender, tgt Target, prop, raw string) ([]string, error) {
	t.Helper()
	var published []string
	err := s.Set(context.Background(), tgt, prop, raw, func(p string) { published = append(published, p) })
	return published, err
}

var tutk = Target{Name: "garage", Info: wyzeapi.CameraInfo{Model: "WYZE_CAKP2JFUS"}, TUTK: true}

func TestSetRoutes(t *testing.T) {
	cases := []struct {
		prop, raw   string
		local       []string
		cloud       []string
		publish     string
		targetModel string
	}{
		{"night_vision", "auto", []string{"garage:night_vision=3"}, nil, "auto", ""},
		{"irled", "on", []string{"garage:irled=true"}, nil, "on", ""},
		{"ir_range", "Near", []string{"garage:ir_range=near"}, nil, "near", ""},
		{"ir_range", "off", []string{"garage:ir_range=off"}, nil, "off", ""},
		{"night_trigger", "Dusk", []string{"garage:night_trigger=dusk"}, nil, "dusk", ""},
		{"hor_flip", "OFF", []string{"garage:hor_flip=false"}, nil, "off", ""},
		{"hor_flip", "on", []string{"garage:hor_flip=true"}, nil, "on", ""},
		{"ver_flip", "1", []string{"garage:ver_flip=false"}, nil, "off", ""},
		{"ver_flip", "2", []string{"garage:ver_flip=true"}, nil, "on", ""},
		{"motion_detection", "off", []string{"garage:motion_detection=false"}, []string{"P1047=0", "P1001=0"}, "off", ""},
		{"motion_detection", "on", []string{"garage:motion_detection=true"}, []string{"P1029=1"}, "on", "WVOD1"},
		{"motion_detection", "off", []string{"garage:motion_detection=false"}, []string{"P1029=0"}, "off", "HL_WCO2"},
		{"notifications", "on", nil, []string{"P1=1"}, "on", ""},
		{"spotlight", "on", []string{"garage:spotlight=true"}, []string{"P1056=1"}, "on", ""},
		{"spotlight", "off", []string{"garage:spotlight=false"}, []string{"floodlight_off"}, "off", "HL_BC"},
		{"siren", "on", []string{"garage:siren=true"}, []string{"siren_on"}, "on", ""},
		{"status_light", "off", []string{"garage:status_light=false"}, nil, "off", ""},
		{"motion_tagging", "on", []string{"garage:motion_tagging=true"}, nil, "on", ""},
		{"bitrate", "1000", []string{"garage:bitrate=1000"}, nil, "1000", ""},
		{"fps", "30", []string{"garage:fps=30"}, nil, "30", ""},
	}
	for _, c := range cases {
		l, cl := &fakeLocal{}, &fakeCloud{}
		s := &Sender{Local: l, Cloud: cl, Log: zerolog.Nop()}
		tgt := tutk
		if c.targetModel != "" {
			tgt.Info.Model = c.targetModel
		}
		pub, err := send(t, s, tgt, c.prop, c.raw)
		if err != nil {
			t.Errorf("%s=%s: %v", c.prop, c.raw, err)
			continue
		}
		if !slices.Equal(l.calls, c.local) || !slices.Equal(cl.calls, c.cloud) {
			t.Errorf("%s=%s: local %v cloud %v, want %v %v", c.prop, c.raw, l.calls, cl.calls, c.local, c.cloud)
		}
		if len(pub) != 1 || pub[0] != c.publish {
			t.Errorf("%s=%s: published %v, want [%s]", c.prop, c.raw, pub, c.publish)
		}
	}
}

func TestSetDeviceSetting(t *testing.T) {
	for _, c := range []struct {
		model, prop, raw string
		tutk             bool
		local, cloud     []string
		publish          string
	}{
		{"HL_PAN4", "night_vision", "auto", false, nil, []string{"night_vision=auto"}, "auto"},
		{"HL_BCP", "irled", "off", false, nil, []string{"irled=off"}, "off"},
		{"ME_WCO3", "status_light", "1", false, nil, []string{"status_light=on"}, "on"},
		{"AN_RSCW", "motion_tagging", "on", true, []string{"cam:motion_tagging=true"}, []string{"motion_tagging=on"}, "on"},
	} {
		l, wake, cl := &fakeLocal{}, &fakeLocal{}, &fakeCloud{}
		s := &Sender{Local: l, Wake: wake, Cloud: cl, Log: zerolog.Nop()}
		pub, err := send(t, s, Target{Name: "cam", Info: wyzeapi.CameraInfo{Model: c.model}, TUTK: c.tutk}, c.prop, c.raw)
		if err != nil || !slices.Equal(pub, []string{c.publish}) {
			t.Errorf("%s %s: %v, published %v", c.model, c.prop, err, pub)
		}
		if !slices.Equal(l.calls, c.local) || len(wake.calls) != 0 || !slices.Equal(cl.calls, c.cloud) {
			t.Errorf("%s %s: local %v wake %v cloud %v", c.model, c.prop, l.calls, wake.calls, cl.calls)
		}
	}
	// The floodlight has no IR setting in the cloud.
	s := &Sender{Cloud: &fakeCloud{}, Log: zerolog.Nop()}
	if _, err := send(t, s, Target{Name: "cam", Info: wyzeapi.CameraInfo{Model: "LD_CFP"}}, "irled", "on"); !errors.Is(err, ErrNoRoute) {
		t.Errorf("LD_CFP irled: %v, want ErrNoRoute", err)
	}
}

func TestSetNonTUTKUsesCloudOnly(t *testing.T) {
	l, cl := &fakeLocal{}, &fakeCloud{}
	s := &Sender{Local: l, Cloud: cl, Log: zerolog.Nop()}
	webrtc := Target{Name: "door", Info: wyzeapi.CameraInfo{Model: "AN_RDB1"}}
	if _, err := send(t, s, webrtc, "siren", "on"); err != nil || len(l.calls) != 0 || !slices.Equal(cl.calls, []string{"siren_on"}) {
		t.Errorf("siren on WebRTC: err %v local %v cloud %v", err, l.calls, cl.calls)
	}
	if _, err := send(t, s, webrtc, "hor_flip", "on"); !errors.Is(err, ErrNoRoute) {
		t.Errorf("flip on WebRTC: err = %v, want ErrNoRoute", err)
	}
}

func TestSetWakesOnlyLocalOnlySettings(t *testing.T) {
	l, w, cl := &fakeLocal{}, &fakeLocal{}, &fakeCloud{}
	s := &Sender{Local: l, Wake: w, Cloud: cl, Log: zerolog.Nop()}
	for _, c := range []struct{ prop, raw string }{{"hor_flip", "on"}, {"siren", "on"}, {"bitrate", "120"}, {"motion_detection", "on"}} {
		if _, err := send(t, s, tutk, c.prop, c.raw); err != nil {
			t.Fatalf("%s: %v", c.prop, err)
		}
	}
	if want := []string{"garage:hor_flip=true", "garage:bitrate=120"}; !slices.Equal(w.calls, want) {
		t.Errorf("woken calls %v, want %v", w.calls, want)
	}
	if want := []string{"garage:siren=true", "garage:motion_detection=true"}; !slices.Equal(l.calls, want) {
		t.Errorf("plain local calls %v, want %v", l.calls, want)
	}
}

func TestSpotlightSkipsGarageDongle(t *testing.T) {
	l, cl := &fakeLocal{}, &fakeCloud{}
	s := &Sender{Local: l, Cloud: cl, Log: zerolog.Nop()}
	garage := tutk
	garage.Info.Dongle = "HL_CGDC"
	if _, err := send(t, s, garage, "spotlight", "on"); err != nil {
		t.Fatalf("local should apply: %v", err)
	}
	if len(cl.calls) != 0 {
		t.Errorf("cloud got %v, want no P1056 write", cl.calls)
	}
	webrtc := Target{Name: "garage2", Info: wyzeapi.CameraInfo{Model: "WYZE_CAKP2JFUS", Dongle: "HL_CGDC"}}
	if _, err := send(t, s, webrtc, "spotlight", "on"); !errors.Is(err, ErrGarageDongle) {
		t.Errorf("err = %v, want ErrGarageDongle", err)
	}
}

func TestSetFallsBackToCloud(t *testing.T) {
	l, cl := &fakeLocal{fail: errors.New("camera offline")}, &fakeCloud{}
	s := &Sender{Local: l, Cloud: cl, Log: zerolog.Nop()}
	pub, err := send(t, s, tutk, "spotlight", "on")
	if err != nil || !slices.Equal(pub, []string{"on"}) {
		t.Errorf("cloud fallback: err %v published %v", err, pub)
	}
	cl.fail = errors.New("cloud down")
	if pub, err := send(t, s, tutk, "spotlight", "on"); err == nil || len(pub) != 0 {
		t.Errorf("both fail: err %v published %v", err, pub)
	}
}

func TestSetRefuses(t *testing.T) {
	s := &Sender{Cloud: &fakeCloud{}, Log: zerolog.Nop()}
	for _, c := range []struct {
		prop, raw string
		want      error
	}{
		{"nope", "on", ErrUnknown},
		{"night_vision", "sometimes", ErrInvalid},
		{"bitrate", "0", ErrInvalid},
		{"bitrate", "1001", ErrInvalid},
		{"fps", "31", ErrInvalid},
		{"status_light", "on", ErrNoRoute},
		{"bitrate", "120", ErrNoRoute},
	} {
		if _, err := send(t, s, tutk, c.prop, c.raw); !errors.Is(err, c.want) {
			t.Errorf("%s=%s: err = %v, want %v", c.prop, c.raw, err, c.want)
		}
	}
}

func TestSetCloudNotSupported(t *testing.T) {
	// A command the cloud does not have for the camera is no route, and
	// not a failure of a local command that worked.
	s := &Sender{Cloud: &fakeCloud{fail: wyzeapi.ErrNotSupported}, Log: zerolog.Nop()}
	if _, err := send(t, s, Target{Name: "bulb"}, "siren", "on"); !errors.Is(err, ErrNoRoute) {
		t.Errorf("cloud only: err = %v, want ErrNoRoute", err)
	}
	s.Local = &fakeLocal{}
	if pub, err := send(t, s, tutk, "siren", "on"); err != nil || len(pub) != 1 {
		t.Errorf("local: published %v, err %v", pub, err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add("night_vision", "auto")
	f.Add("hor_flip", " ON ")
	f.Add("bitrate", "120")
	f.Add("nope", "on")
	f.Add("", "")
	f.Fuzz(func(t *testing.T, property, raw string) {
		publish, ok := Parse(property, raw)
		if !ok {
			if publish != "" {
				t.Fatalf("rejected value leaked output: %q", publish)
			}
			return
		}
		if !Known(property) {
			t.Fatalf("accepted a value for unknown property %q", property)
		}
		if publish == "" {
			t.Fatalf("accepted %q=%q with empty output", property, raw)
		}
	})
}

func TestSpotlightLocalLightUsesLightSender(t *testing.T) {
	l, light, cl := &fakeLocal{}, &fakeLocal{}, &fakeCloud{}
	s := &Sender{Local: l, Light: light, Cloud: cl, Log: zerolog.Nop()}

	flood := Target{Name: "yard", Info: wyzeapi.CameraInfo{Model: "HL_CFL2"}, TUTK: true}
	bulb := Target{Name: "porch", Info: wyzeapi.CameraInfo{Model: "HL_BC"}, LightStream: "porch_tutk"}
	noTUTK := Target{Name: "shed", Info: wyzeapi.CameraInfo{Model: "HL_BC"}}
	for _, tgt := range []Target{flood, bulb, noTUTK} {
		if _, err := send(t, s, tgt, "spotlight", "on"); err != nil {
			t.Fatalf("%s: %v", tgt.Name, err)
		}
	}
	if want := []string{"yard:spotlight=true", "porch_tutk:spotlight=true"}; !slices.Equal(light.calls, want) {
		t.Errorf("light calls %v, want %v", light.calls, want)
	}
	if len(l.calls) != 0 {
		t.Errorf("plain local calls %v, want none", l.calls)
	}
	if want := []string{"P1056=1", "floodlight_on", "floodlight_on"}; !slices.Equal(cl.calls, want) {
		t.Errorf("cloud calls %v, want %v", cl.calls, want)
	}
}

func TestSpotlightV4(t *testing.T) {
	v4 := func(dongle string) Target {
		return Target{Name: "gate", Info: wyzeapi.CameraInfo{Model: "HL_CAM4", Dongle: dongle}, TUTK: true}
	}
	for _, tt := range []struct {
		dongle       string
		light, cloud []string
	}{
		{"", []string{"gate:spotlight=true"}, nil},
		{"HL_CGDC", []string{"gate:spotlight=true"}, nil},
		{"HL_CAM3SS", nil, []string{"P1056=1"}},
	} {
		l, light, cl := &fakeLocal{}, &fakeLocal{}, &fakeCloud{}
		s := &Sender{Local: l, Light: light, Cloud: cl, Log: zerolog.Nop()}
		if _, err := send(t, s, v4(tt.dongle), "spotlight", "on"); err != nil {
			t.Fatalf("dongle %q: %v", tt.dongle, err)
		}
		if !slices.Equal(light.calls, tt.light) || !slices.Equal(cl.calls, tt.cloud) || len(l.calls) != 0 {
			t.Errorf("dongle %q: light %v, cloud %v, local %v; want %v, %v, none", tt.dongle, light.calls, cl.calls, l.calls, tt.light, tt.cloud)
		}
	}

	s := &Sender{Light: &fakeLocal{fail: errors.New("offline")}, Cloud: &fakeCloud{}, Log: zerolog.Nop()}
	if published, err := send(t, s, v4(""), "spotlight", "on"); err == nil || len(published) != 0 {
		t.Errorf("failed local command: published %q, err %v; want an error and no state", published, err)
	}
}

type fakeLake struct {
	calls []string
	fail  error
}

func (f *fakeLake) SetSiren(_ context.Context, cam string, on bool) error {
	f.calls = append(f.calls, fmt.Sprintf("%s=%t", cam, on))
	return f.fail
}

func (f *fakeLake) SetLight(_ context.Context, cam, property string, on bool) error {
	f.calls = append(f.calls, fmt.Sprintf("%s %s=%t", cam, property, on))
	return f.fail
}

// A light goes over the live session from the firmware that takes it, and
// to the cloud each time: the session gives no reply.
func TestLightOverLake(t *testing.T) {
	for _, tc := range []struct {
		model, fw string
		want      []string
	}{
		{"HL_PAN4", "4.70.0.920", []string{"c spotlight::on=true"}},
		{"HL_PAN4", "4.69.9.9999", nil},
		{"HL_BCP", "", []string{"c floodlight::on=true"}},
		{"HL_BC", "99.0.0.0", nil},
	} {
		l, c := &fakeLake{}, &fakeCloud{}
		s := &Sender{Lake: l, Cloud: c, Log: zerolog.Nop()}
		cam := Target{Name: "c", Info: wyzeapi.CameraInfo{Model: tc.model, FWVersion: tc.fw}}
		if _, err := send(t, s, cam, "spotlight", "on"); err != nil {
			t.Errorf("%s %s: %v", tc.model, tc.fw, err)
		}
		if !slices.Equal(l.calls, tc.want) || len(c.calls) != 1 {
			t.Errorf("%s %s: lake %v, cloud %v", tc.model, tc.fw, l.calls, c.calls)
		}
	}
}

func TestSirenOverLake(t *testing.T) {
	l := &fakeLake{}
	s := &Sender{Lake: l, Log: zerolog.Nop()}
	bulb := Target{Name: "bulb", Info: wyzeapi.CameraInfo{Model: "HL_BCP"}}
	pub, err := send(t, s, bulb, "siren", "on")
	if err != nil || !slices.Equal(pub, []string{"on"}) || !slices.Equal(l.calls, []string{"bulb=true"}) {
		t.Fatalf("err %v published %v calls %v", err, pub, l.calls)
	}
	l.fail = wyzectl.ErrCameraOffline
	if pub, err := send(t, s, bulb, "siren", "off"); !errors.Is(err, wyzectl.ErrCameraOffline) || len(pub) != 0 {
		t.Errorf("no session: err %v published %v", err, pub)
	}
	l.calls = nil
	pan := Target{Name: "pan", Info: wyzeapi.CameraInfo{Model: "HL_PAN4"}}
	if _, err := send(t, s, pan, "siren", "on"); !errors.Is(err, ErrNoRoute) || len(l.calls) != 0 {
		t.Errorf("Pan v4: err %v calls %v", err, l.calls)
	}
}

type fakeGwell struct {
	calls []string
	fail  error
}

func (f *fakeGwell) SetNightVision(_ context.Context, mac string, lenses int, m wyzectl.NightVisionMode) error {
	f.calls = append(f.calls, fmt.Sprintf("%s:%d=%s", mac, lenses, m))
	return f.fail
}

func (f *fakeGwell) SetSetting(_ context.Context, mac string, lenses int, name string, value int) error {
	f.calls = append(f.calls, fmt.Sprintf("%s:%d %s=%d", mac, lenses, name, value))
	return f.fail
}

func (f *fakeGwell) QuickReply(_ context.Context, mac string, n int) error {
	f.calls = append(f.calls, fmt.Sprintf("%s reply %d", mac, n))
	return f.fail
}

func TestQuickReplyOverGwell(t *testing.T) {
	g, cl := &fakeGwell{}, &fakeCloud{}
	s := &Sender{Gwell: g, Cloud: cl, Log: zerolog.Nop()}
	pro := Target{Name: "pro", Info: wyzeapi.CameraInfo{Model: "GW_BE1", MAC: "AABB", FWVersion: "1.0.77"}}
	duo := Target{Name: "duo", Info: wyzeapi.CameraInfo{Model: "GW_DBD", MAC: "CCDD"}}
	for _, tt := range []struct {
		to    Target
		reply string
	}{{pro, "help"}, {duo, "Tone"}} {
		if _, err := send(t, s, tt.to, "quick_reply", tt.reply); err != nil {
			t.Errorf("%s %s: %v", tt.to.Name, tt.reply, err)
		}
	}
	if _, err := send(t, s, pro, "quick_reply", "tone"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a reply that the doorbell does not have: %v", err)
	}
	if want := []string{"AABB reply 0", "CCDD reply 4"}; !slices.Equal(g.calls, want) || len(cl.calls) != 0 {
		t.Errorf("calls %v, want %v; cloud %v", g.calls, want, cl.calls)
	}
}

func TestSettingsOverGwell(t *testing.T) {
	g := &fakeGwell{}
	s := &Sender{Gwell: g, Cloud: &fakeCloud{}, Log: zerolog.Nop()}
	duo := Target{Name: "duo", Info: wyzeapi.CameraInfo{Model: "GW_DUO", MAC: "AABB"}}
	for _, set := range [][2]string{
		{"night_trigger", "dusk"}, {"night_trigger", "dark"}, {"irled", "on"}, {"status_light", "off"}, {"motion_tagging", "on"},
	} {
		if !duo.Info.HasGwellSetting(set[0]) {
			t.Errorf("HasGwellSetting(%s) is false", set[0])
		}
		if _, err := send(t, s, duo, set[0], set[1]); err != nil {
			t.Errorf("%v: %v", set, err)
		}
	}
	want := []string{"AABB:2 night_trigger=1", "AABB:2 night_trigger=0", "AABB:2 irled=1", "AABB:2 status_light=0", "AABB:2 motion_tagging=1"}
	if !slices.Equal(g.calls, want) {
		t.Errorf("calls %v\nwant %v", g.calls, want)
	}
}

func TestPanSpeedOverGwell(t *testing.T) {
	g := &fakeGwell{}
	s := &Sender{Gwell: g, Cloud: &fakeCloud{}, Log: zerolog.Nop()}
	lite := Target{Name: "lite", Info: wyzeapi.CameraInfo{Model: "GW_PANOG", MAC: "AABB"}}
	for _, speed := range []string{"1", "2", "3"} {
		if pub, err := send(t, s, lite, "pan_speed", speed); err != nil || !slices.Equal(pub, []string{speed}) {
			t.Errorf("speed %s: published %v, %v", speed, pub, err)
		}
	}
	if want := []string{"AABB:1 pan_speed=1", "AABB:1 pan_speed=6", "AABB:1 pan_speed=10"}; !slices.Equal(g.calls, want) {
		t.Errorf("calls %v, want %v", g.calls, want)
	}
	for n, want := range map[int]string{1: "1", 6: "2", 10: "3", 4: ""} {
		if got := GwellValues(lite.Info, map[string]int{"pan_speed": n})["pan_speed"]; got != want {
			t.Errorf("camera value %d is %q, want %q", n, got, want)
		}
	}
}

func TestDoorbellProSettings(t *testing.T) {
	g := &fakeGwell{}
	s := &Sender{Gwell: g, Log: zerolog.Nop()}
	door := Target{Name: "door", Info: wyzeapi.CameraInfo{Model: "GW_BE1", MAC: "AABB"}}
	for _, set := range [][2]string{{"wdr", "on"}, {"motion_level", "5"}, {"motion_level", "1"}} {
		if _, err := send(t, s, door, set[0], set[1]); err != nil {
			t.Errorf("%v: %v", set, err)
		}
	}
	want := []string{"AABB:1 wdr=1", "AABB:1 motion_level=0", "AABB:1 motion_level=4"}
	if !slices.Equal(g.calls, want) {
		t.Errorf("calls %v\nwant %v", g.calls, want)
	}
	// Both names are the same property on the camera, with other scales.
	for _, name := range []string{"motion_sensitivity", "irled"} {
		if _, err := send(t, s, door, name, "1"); !errors.Is(err, ErrNoRoute) {
			t.Errorf("%s on GW_BE1: %v", name, err)
		}
	}
	for _, level := range []string{"0", "6"} {
		if _, ok := Parse("motion_level", level); ok {
			t.Errorf("motion_level %s is accepted", level)
		}
	}
}

func TestGwellValues(t *testing.T) {
	read := map[string]int{"night_vision": 2, "night_trigger": 1, "irled": 0, "wdr": 1, "motion_level": 1, "motion_sensitivity": 1, "other": 1}
	for model, want := range map[string]map[string]string{
		"GW_BE1": {"night_vision": "on", "wdr": "on", "motion_level": "4"},
		"GW_GC1": {"night_vision": "on", "night_trigger": "dusk", "irled": "off", "motion_sensitivity": "1"},
		"GW_NEW": {},
	} {
		if got := GwellValues(wyzeapi.CameraInfo{Model: model}, read); !maps.Equal(got, want) {
			t.Errorf("%s: %v, want %v", model, got, want)
		}
	}
}

func TestNightVisionOverGwell(t *testing.T) {
	l, g := &fakeLocal{}, &fakeGwell{}
	s := &Sender{Local: l, Gwell: g, Log: zerolog.Nop()}
	duo := Target{Name: "duo", Info: wyzeapi.CameraInfo{Model: "GW_DUO", MAC: "GW_DUO_AABB"}}
	pub, err := send(t, s, duo, "night_vision", "on")
	if err != nil || !slices.Equal(pub, []string{"on"}) || !slices.Equal(g.calls, []string{"GW_DUO_AABB:2=on"}) || len(l.calls) != 0 {
		t.Fatalf("duo: err %v published %v gwell %v local %v", err, pub, g.calls, l.calls)
	}

	// A failed set publishes nothing.
	g.fail = errors.New("not confirmed")
	if pub, err := send(t, s, duo, "night_vision", "off"); err == nil || len(pub) != 0 {
		t.Fatalf("failed set: err %v published %v", err, pub)
	}

	// Other settings and other cameras do not go to gwell-proxy.
	g.calls, g.fail = nil, nil
	if _, err := send(t, s, duo, "hor_flip", "on"); !errors.Is(err, ErrNoRoute) {
		t.Errorf("flip on Duo: %v", err)
	}
	door := Target{Name: "door", Info: wyzeapi.CameraInfo{Model: "AN_RDB1"}}
	if _, err := send(t, s, door, "night_vision", "on"); !errors.Is(err, ErrNoRoute) {
		t.Errorf("night vision on AN_RDB1: %v", err)
	}
	if _, err := send(t, s, tutk, "night_vision", "auto"); err != nil || len(g.calls) != 0 || len(l.calls) != 1 {
		t.Errorf("TUTK: err %v gwell %v local %v", err, g.calls, l.calls)
	}
	if _, err := send(t, &Sender{Log: zerolog.Nop()}, duo, "night_vision", "on"); !errors.Is(err, ErrNoRoute) {
		t.Errorf("no gwell client: %v", err)
	}
}
