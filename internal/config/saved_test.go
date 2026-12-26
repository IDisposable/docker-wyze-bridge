package config

import (
	"slices"
	"testing"
)

func TestSavedOptionsWinOverTheEnvironment(t *testing.T) {
	t.Setenv("AUTO_WAKE_FRONT_DOOR", "false")
	t.Setenv("RECORD_FRONT_DOOR", "true")
	t.Setenv("PTZ_INVERT_FRONT_DOOR", "yes")
	t.Setenv("SPLIT_LENSES_FRONT_DOOR", "true")
	t.Setenv("QUALITY_FRONT_DOOR", "sd")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	check := func(when string, wake, record, split bool, invert string) {
		t.Helper()
		if on, ok := cfg.CamAutoWake("front_door"); !ok || on != wake {
			t.Errorf("%s: auto wake %v %v", when, on, ok)
		}
		if on := cfg.CamRecord("front_door"); on != record {
			t.Errorf("%s: record %v", when, on)
		}
		if on := cfg.CamSplitLenses("front_door"); on != split {
			t.Errorf("%s: split lenses %v", when, on)
		}
		if v := cfg.CamPTZInvert("front_door"); v != invert {
			t.Errorf("%s: PTZ invert %q", when, v)
		}
		if q := cfg.CamQuality("front_door"); q != "sd" {
			t.Errorf("%s: quality %q", when, q)
		}
	}
	check("environment", false, true, true, "yes")
	cfg.SetSavedOptions("front_door", map[string]string{
		OptAutoWake: "on", OptRecord: "off", OptSplitLenses: "off", OptPTZInvert: PTZInvertFollow,
	})
	check("saved", true, false, false, PTZInvertFollow)
	if _, ok := cfg.CamAutoWake("yard"); ok {
		t.Error("another camera has the saved option")
	}
	cfg.SetSavedOptions("front_door", map[string]string{OptAutoWake: "maybe", "fps": "on"})
	check("values that do not exist", false, true, true, "yes")
}

func TestSavedSubstreamReplacesTheEnvironment(t *testing.T) {
	t.Setenv("SUBSTREAM", "true")
	t.Setenv("SUBSTREAM_CODEC", "h264")
	t.Setenv("SUBSTREAM_WIDTH_YARD", "1280")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		value    string
		width    int
		full, sd bool
	}{
		{"h264", 0, true, false},
		{"sd", 0, false, true},
		{"off", 0, false, false},
		{"", 1280, false, true},
	} {
		cfg.SetSavedOptions("yard", map[string]string{OptSubstream: tt.value})
		if w, full, sd := cfg.CamSubstreamWidth("yard"), cfg.CamFullSubstream("yard"), cfg.CamSubstream("yard"); w != tt.width || full != tt.full || sd != tt.sd {
			t.Errorf("%q: width %d, full %v, sd %v", tt.value, w, full, sd)
		}
	}
}

func TestCamSnapshot(t *testing.T) {
	cfg := &Config{}
	if _, ok := cfg.CamSnapshot("yard"); ok {
		t.Error("a choice with no list and no saved option")
	}
	cfg.SnapshotCameras = []string{"FRONT_DOOR", "Back Yard"}
	for name, want := range map[string]bool{"front_door": true, "back_yard": true, "garage": false} {
		if on, ok := cfg.CamSnapshot(name); !ok || on != want {
			t.Errorf("%s: %v %v", name, on, ok)
		}
	}
	cfg.SetSavedOptions("garage", map[string]string{OptSnapshot: "on"})
	if on, _ := cfg.CamSnapshot("garage"); !on {
		t.Error("the list wins over the saved option")
	}
	if on, ok := cfg.Defaults().CamSnapshot("garage"); on || !ok {
		t.Errorf("default: %v %v", on, ok)
	}
}

// Each reader gives the same value through Defaults when nothing is saved.
func TestDefaults(t *testing.T) {
	t.Setenv("AUDIO", "false")
	t.Setenv("RECORD_ALL", "true")
	t.Setenv("SUBSTREAM", "true")
	t.Setenv("SUBSTREAM_CODEC", "h264")
	t.Setenv("SPLIT_LENSES", "true")
	t.Setenv("AUTO_WAKE_YARD", "true")
	t.Setenv("PTZ_INVERT_YARD", "yes")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	read := func(c *Config) []any {
		wake, _ := c.CamAutoWake("yard")
		return []any{c.CamAudio("yard"), c.CamRecord("yard"), c.CamSubstream("yard"), c.CamFullSubstream("yard"),
			c.CamSubstreamWidth("yard"), c.CamSplitLenses("yard"), wake, c.CamPTZInvert("yard")}
	}
	want := read(cfg)
	cfg.SetSavedOptions("yard", map[string]string{
		OptAudio: "on", OptRecord: "off", OptSubstream: "off", OptSplitLenses: "off", OptAutoWake: "off", OptPTZInvert: "no",
	})
	if got := read(cfg.Defaults()); !slices.Equal(got, want) {
		t.Errorf("defaults %v, want %v", got, want)
	}
	for i, v := range read(cfg) {
		if i != 4 && v == want[i] { // no width before and after
			t.Errorf("reader %d ignores the saved option", i)
		}
	}
}

func TestValidCamOption(t *testing.T) {
	for _, tt := range []struct {
		option, value string
		want          bool
	}{
		{OptAutoWake, "on", true},
		{OptAutoWake, "", true},
		{OptAutoWake, "yes", false},
		{OptPTZInvert, "follow", true},
		{"rtsp_url", "", false},
	} {
		if got := ValidCamOption(tt.option, tt.value); got != tt.want {
			t.Errorf("%s = %q: %v", tt.option, tt.value, got)
		}
	}
}
