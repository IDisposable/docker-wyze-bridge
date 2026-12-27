package mqtt

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestSettingsDiscovery(t *testing.T) {
	c, got := recordingClient()
	for name, model := range map[string]string{"v3": "WYZE_CAKP2JFUS", "bulb": "HL_BCP", "pan": "HL_PAN3"} {
		c.PublishDiscovery(camera.NewCamera(wyzeapi.CameraInfo{Name: name, MAC: name, Model: model}, "hd", true, false))
	}
	config := func(topic string) map[string]any {
		var m map[string]any
		if raw := got["homeassistant/"+topic+"/config"]; raw != "" {
			if err := json.Unmarshal([]byte(raw), &m); err != nil {
				t.Fatal(err)
			}
		}
		return m
	}
	if m := config("switch/v3_time_watermark"); m["command_topic"] != "wyze/v3/set/time_watermark" || m["payload_on"] != "on" {
		t.Errorf("time_watermark: %v", m)
	}
	if m := config("number/v3_motion_sensitivity"); m["min"] != 1.0 || m["max"] != 100.0 || m["unit_of_measurement"] != "%" {
		t.Errorf("motion_sensitivity: %v", m)
	}
	if m := config("light/bulb_bulb"); m["command_topic"] != "wyze/bulb/set/bulb" || m["rgb_command_topic"] != "wyze/bulb/set/bulb_color" || m["max_kelvin"] != 6500.0 {
		t.Errorf("bulb: %v", m)
	}
	if config("switch/pan_motion_tracking") == nil {
		t.Error("the Pan v3 has no motion tracking switch")
	}
	for _, topic := range []string{"light/v3_bulb", "switch/v3_motion_tracking", "switch/v3_rotate", "number/bulb_fps"} {
		if config(topic) != nil {
			t.Errorf("published %s", topic)
		}
	}

	// Each entity goes away with its camera.
	for _, mac := range []string{"v3", "bulb", "pan"} {
		c.RemoveDiscovery(mac)
	}
	for topic, payload := range got {
		if payload != "" {
			t.Errorf("%s stays after RemoveDiscovery", topic)
		}
	}
}

func TestDispatchSet_CatalogSettings(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "pan", Model: "HL_PAN3"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, false)
	got := capture(c)
	for _, cmd := range [][2]string{
		{"time_watermark", "off"}, {"sound_sensitivity", "30"}, {"motion_tracking", "1"}, {"pan_cruise", "2"},
		{"sound_sensitivity", "101"}, {"nope", "on"},
	} {
		c.dispatchSet("pan", cmd[0], cmd[1])
	}
	settle(t, c, "pan")
	if want := []string{"pan:time_watermark=false", "pan:sound_sensitivity=30", "pan:motion_tracking=true", "pan:pan_cruise=false"}; !slices.Equal(ctl.settings, want) {
		t.Errorf("sent %v, want %v", ctl.settings, want)
	}
	g := got()
	if g["wyze/pan/time_watermark"] != "off" || g["wyze/pan/sound_sensitivity"] != "30" || g["wyze/pan/motion_tracking"] != "on" || g["wyze/pan/pan_cruise"] != "off" || len(g) != 4 {
		t.Errorf("published %v", g)
	}
}
