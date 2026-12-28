package wyzeapi

import (
	"maps"
	"strings"
	"testing"
)

func TestPropSettings(t *testing.T) {
	s, c := newDeviceMgmtServer(t, `{"code":"1"}`)
	c.WyzeURL = s.URL
	v4 := CameraInfo{MAC: "AABB", Model: "HL_CAM4"}
	for _, tt := range []struct{ name, value, pid, want string }{
		{"spotlight_brightness", "100", "P1067", "255"},
		{"spotlight_brightness", "1", "P1067", "3"},
		{"motion_light", "on", "P1069", "1"},
		{"motion_light", "off", "P1069", "2"},
		{"motion_light_time", "180", "P1070", "180"},
		{"warning_sound", "off", "P1075", "0"},
		{"warning_tone", "tone", "P1076", "1"},
		{"warning_interval", "once", "P1077", "3"},
	} {
		if err := c.SetDeviceSetting(v4, tt.name, tt.value); err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if s.path != "/v2/device/set_property" || s.body["pid"] != tt.pid || s.body["pvalue"] != tt.want {
			t.Errorf("%s %s: sent %s %v=%v, want %s=%s", tt.name, tt.value, s.path, s.body["pid"], s.body["pvalue"], tt.pid, tt.want)
		}
		if got := v4.PropSettings(map[string]string{tt.pid: tt.want}); !maps.Equal(got, map[string]string{tt.name: tt.value}) {
			t.Errorf("%s=%s reads %v, want %s", tt.pid, tt.want, got, tt.value)
		}
	}
	calls := s.calls
	for name, value := range map[string]string{"spotlight_brightness": "0", "motion_light": "", "motion_light_time": "long", "warning_tone": "2"} {
		if err := c.SetDeviceSetting(v4, name, value); err == nil {
			t.Errorf("%s takes %q", name, value)
		}
	}
	if s.calls != calls {
		t.Error("a bad value went to the cloud")
	}
	bad := map[string]string{"P1067": "256", "P1069": "0", "P1070": "", "P1075": "2", "P1076": "-1", "P1077": "x"}
	if got := v4.PropSettings(bad); len(got) != 0 {
		t.Errorf("unknown numbers read %v", got)
	}
	if v3 := (CameraInfo{Model: "WYZE_CAKP2JFUS"}); v3.HasCloudSetting("motion_light") || len(v3.PropSettings(map[string]string{"P1069": "1"})) != 0 {
		t.Error("the V3 has the settings of the V4")
	}
}

// The service puts a refused property in a reply that is a success.
func TestDeviceMgmtRefused(t *testing.T) {
	_, c := newDeviceMgmtServer(t, `{"code":"1","data":{"resultList":[{"code":"0","handlerId":null,"msg":"InvalidProp"}]}}`)
	err := c.SetDeviceSetting(CameraInfo{MAC: "AABB", Model: "HL_PAN4"}, "motion_light", "on")
	if err == nil || !strings.Contains(err.Error(), "InvalidProp") {
		t.Errorf("err = %v, want the refusal", err)
	}
}
