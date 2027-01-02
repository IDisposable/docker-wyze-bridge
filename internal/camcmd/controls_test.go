package camcmd

import (
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

func TestControlsMatchSettings(t *testing.T) {
	seen := map[string]bool{}
	for _, ctl := range Controls {
		if seen[ctl.Property] {
			t.Errorf("%s is in the catalog twice", ctl.Property)
		}
		seen[ctl.Property] = true
		if !slices.Contains(Groups, ctl.Group) || ctl.Label == "" {
			t.Errorf("%s: group %q, label %q", ctl.Property, ctl.Group, ctl.Label)
		}
		var good, bad []string
		for _, o := range ctl.Options {
			good = append(good, o.Value)
		}
		switch {
		case ctl.Color:
			good, bad = []string{"#ff8000"}, []string{"ff8000", "#ff80", "red"}
		case ctl.Max > 0:
			good = []string{itoa(ctl.Min), itoa(ctl.Max)}
			bad = []string{itoa(ctl.Min - 1), itoa(ctl.Max + 1)}
		}
		for _, v := range good {
			if _, ok := Parse(ctl.Property, v); !ok {
				t.Errorf("%s does not take %q", ctl.Property, v)
			}
		}
		for _, v := range append(bad, "nope") {
			if _, ok := Parse(ctl.Property, v); ok {
				t.Errorf("%s takes %q", ctl.Property, v)
			}
		}
	}
	for name := range settings {
		if !seen[name] {
			t.Errorf("%s is not in the catalog", name)
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestPathsHas(t *testing.T) {
	for _, c := range []struct {
		model             string
		tutk, cloud, gwel bool
		has, not          []string
	}{
		{"HL_CAM4", true, true, false,
			[]string{"time_watermark", "motion_sensitivity", "sound_detection", "spotlight_brightness", "siren", "fps",
				"motion_light", "motion_light_time", "warning_sound", "warning_tone", "warning_interval"},
			[]string{"rotate", "motion_tracking", "bulb", "siren_light", "speaker_volume"}},
		{"HL_CAM4", true, false, false, []string{"spotlight"}, []string{"spotlight_brightness", "notifications", "motion_light"}},
		{"WYZEC1", true, true, false, []string{"time_watermark"}, []string{"sound_detection", "motion_sensitivity"}},
		{"HL_PAN2", true, true, false, []string{"motion_tracking", "pan_cruise"}, []string{"power_saving", "pan_speed"}},
		{"HL_BCP", false, true, false, []string{"bulb", "bulb_color", "record_sound"}, []string{"fps", "hor_flip"}},
		{"ME_WCO3", false, true, false, []string{"power_saving", "motion_tracking", "pan_cruise", "pan_speed"}, []string{"bulb"}},
		{"GW_PANOG", false, true, true, []string{"motion_tracking", "pan_cruise", "pan_speed", "night_vision", "rotate"}, nil},
		{"GW_OG2", false, true, true, []string{"night_vision", "wdr", "siren_light"}, []string{"motion_level"}},
		{"GW_NEW", false, true, true, nil, []string{"night_vision", "wdr"}},
		{"GW_PANOG", false, true, false, []string{"warning_sound"}, []string{"motion_tracking", "pan_cruise", "pan_speed"}},
		{"GW_DUO", false, true, true, []string{"warning_sound", "pan_cruise"}, []string{"motion_tracking", "warning_tone", "warning_interval"}},
		{"HL_CAM4B", false, true, false, []string{"motion_light_time"}, []string{"motion_tracking", "pan_cruise", "pan_speed", "motion_light"}},
		{"AN_RSCW", false, true, false, []string{"motion_light", "light_for"}, []string{"motion_light_time"}},
		{"HL_CFL2", true, true, false, []string{"siren_light", "spotlight_brightness"}, nil},
		{"GW_GC1", false, true, true, []string{"rotate", "motion_sensitivity", "record_sound"}, []string{"sound_detection", "fps"}},
		{"GW_GC1", false, true, false, nil, []string{"rotate", "night_vision"}},
		{"GW_BE1", false, true, false, []string{"notifications"}, []string{"night_vision", "bulb"}},
		{"HL_BC", false, true, false, []string{"warning_sound", "warning_tone"}, []string{"ring_chime"}},
		{"WYZEDB3", true, true, false, []string{"quick_reply"}, []string{"ring_chime"}},
		{"WYZEDB3", true, false, false, nil, []string{"quick_reply"}},
		{"ME_DB1", false, true, false, []string{"quick_reply", "ring_chime", "chime_type", "chime_length"}, nil},
		{"LD_CFP", false, true, false, []string{"spotlight_brightness", "siren_light", "ambient_brightness"}, []string{"chime_type"}},
		{"GW_DBD", false, true, true, []string{"quick_reply"}, []string{"ring_chime"}},
		{"GW_DBD", false, true, false, nil, []string{"quick_reply"}},
	} {
		p := Paths{Info: wyzeapi.CameraInfo{Model: c.model}, TUTK: c.tutk, Cloud: c.cloud, Gwell: c.gwel}
		for _, name := range c.has {
			if !p.Has(name) {
				t.Errorf("%s has no %s", c.model, name)
			}
		}
		for _, name := range append(c.not, "nope") {
			if p.Has(name) {
				t.Errorf("%s has %s", c.model, name)
			}
		}
	}
}

func TestPressOptions(t *testing.T) {
	i := slices.IndexFunc(Controls, func(c Control) bool { return c.Property == "quick_reply" })
	for model, want := range map[string]int{"WYZEDB3": 3, "GW_DBD": 5, "HL_CAM4": 0} {
		if got := (Paths{Info: wyzeapi.CameraInfo{Model: model}}).Options(Controls[i]); len(got) != want {
			t.Errorf("%s has replies %v, want %d", model, got, want)
		}
	}
	if len(Controls[i].Options) != 5 {
		t.Error("Options changed the catalog")
	}
	for name, want := range map[string]bool{"quick_reply": true, "ring_chime": true, "siren": false, "nope": false} {
		if Press(name) != want {
			t.Errorf("Press(%s) is not %v", name, want)
		}
	}
}

func TestNewSettingRoutes(t *testing.T) {
	for _, c := range []struct {
		model, prop, raw string
		tutk             bool
		light            string
		local, lightCall string
		gwell, cloud     string
	}{
		{model: "WYZE_CAKP2JFUS", prop: "time_watermark", raw: "off", tutk: true, local: "cam:time_watermark=false"},
		{model: "WYZE_CAKP2JFUS", prop: "motion_sensitivity", raw: "40", tutk: true, local: "cam:motion_sensitivity=40"},
		{model: "HL_PAN2", prop: "motion_tracking", raw: "on", tutk: true, local: "cam:motion_tracking=true"},
		{model: "HL_PAN2", prop: "pan_cruise", raw: "1", tutk: true, local: "cam:pan_cruise=true"},
		{model: "HL_PAN4", prop: "pan_cruise", raw: "off", cloud: "pan_cruise=off"},
		{model: "HL_CAM4", prop: "spotlight_brightness", raw: "70", tutk: true, cloud: "spotlight_brightness=70"},
		{model: "HL_CAM4", prop: "motion_light", raw: "on", tutk: true, cloud: "motion_light=on"},
		{model: "HL_CFL2", prop: "spotlight_brightness", raw: "70", tutk: true, lightCall: `cam:light={"brightness":70}`},
		{model: "HL_CFL2", prop: "siren_light", raw: "off", tutk: true, lightCall: `cam:light={"flash_with_siren":false}`},
		{model: "HL_BC", prop: "siren", raw: "on", light: "cam_light", lightCall: "cam_light:siren=true", cloud: "siren_on"},
		{model: "HL_BC", prop: "logo_watermark", raw: "on", light: "cam_light", lightCall: "cam_light:logo_watermark=true"},
		{model: "HL_BCP", prop: "bulb_color", raw: "#FF8000", cloud: "bulb_color=#ff8000"},
		{model: "ME_WCO3", prop: "power_saving", raw: "1", cloud: "power_saving=on"},
	} {
		l, light, cl := &fakeLocal{}, &fakeLocal{}, &fakeCloud{}
		s := &Sender{Local: l, Light: light, Cloud: cl, Log: zerolog.Nop()}
		tgt := Target{Name: "cam", Info: wyzeapi.CameraInfo{Model: c.model}, TUTK: c.tutk, LightStream: c.light}
		if _, err := send(t, s, tgt, c.prop, c.raw); err != nil {
			t.Errorf("%s %s: %v", c.model, c.prop, err)
		}
		for _, w := range []struct {
			path, want string
			got        []string
		}{{"local", c.local, l.calls}, {"light", c.lightCall, light.calls}, {"cloud", c.cloud, cl.calls}} {
			var want []string
			if w.want != "" {
				want = []string{w.want}
			}
			if !slices.Equal(w.got, want) {
				t.Errorf("%s %s %s: got %v, want %v", c.model, c.prop, w.path, w.got, want)
			}
		}
	}
}

func TestReadValues(t *testing.T) {
	got := ParamValues(map[string]any{"8": 1.0, "15": 2.0, "26": 0.0, "47": "2", "23": 128.0, "24": 255.0})
	want := map[string]string{"time_watermark": "on", "sound_detection": "off", "logo_watermark": "off", "motion_sensitivity": "51", "sound_sensitivity": "100"}
	if !maps.Equal(got, want) {
		t.Errorf("params %v, want %v", got, want)
	}
	kit := wyzeapi.CameraInfo{Model: "WYZE_CAKP2JFUS", Dongle: "HL_CFL"}
	for dongle, want := range map[string]bool{"HL_CFL": true, "HL_CAM3SS": false, "HL_CGDC": false, "": false} {
		kit.Dongle = dongle
		if got := (Paths{Info: kit, TUTK: true, Cloud: true}).Has("spotlight_brightness"); got != want {
			t.Errorf("V3 with %q: brightness %v", dongle, got)
		}
	}
	on, n := false, 30
	light := LightValues("HL_CFL2", wyzectl.LightInfo{On: &on, Brightness: &n})
	if want := map[string]string{"spotlight": "off", "spotlight_brightness": "30"}; !maps.Equal(light, want) {
		t.Errorf("light %v, want %v", light, want)
	}
	if light = LightValues("HL_CAM4", wyzectl.LightInfo{On: &on, Brightness: &n}); !maps.Equal(light, map[string]string{"spotlight": "off"}) {
		t.Errorf("V4 light %v, want no brightness", light)
	}
}
