package mqtt

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/rs/zerolog"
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
		if payload != "" && strings.HasPrefix(topic, "homeassistant/") {
			t.Errorf("%s stays after RemoveDiscovery", topic)
		}
	}
}

// A setting that goes over the cloud or Gwell works with no stream, so its
// entity follows the bridge.
func TestSettingsAvailability(t *testing.T) {
	c, got := recordingClient()
	c.camMgr = camera.NewManager(&config.Config{}, nil, nil, zerolog.Nop())
	c.gwell = nopGwell{}
	c.sirenEnabled = true
	for name, model := range map[string]string{"v3": "WYZE_CAKP2JFUS", "bell": "GW_DBD", "bulb": "HL_BCP", "lite": "GW_PANOG", "og": "GW_GC1"} {
		c.PublishDiscovery(camera.NewCamera(wyzeapi.CameraInfo{Name: name, MAC: name, Model: model}, "hd", true, false))
	}
	const bridge = "wyze/bridge/state"
	for topic, want := range map[string]string{
		"switch/v3_stream":             bridge,
		"switch/v3_power":              bridge,
		"select/v3_night_vision":       "wyze/v3/state",
		"switch/v3_time_watermark":     "wyze/v3/state",
		"switch/v3_hor_flip":           "wyze/v3/state",
		"select/bell_night_vision":     bridge,
		"switch/bell_irled":            bridge,
		"switch/bell_status_light":     bridge,
		"switch/bell_motion_detection": bridge,
		"switch/bell_time_watermark":   bridge,
		"select/bell_night_trigger":    bridge,
		"camera/bell":                  "wyze/bell/state",
		"switch/bulb_spotlight":        bridge,
		"light/bulb_bulb":              bridge,
		"siren/bulb_alarm":             "wyze/bulb/state",
		"siren/lite_alarm":             bridge,
		"switch/lite_pan_cruise":       bridge,
	} {
		var m struct {
			Mode  string              `json:"availability_mode"`
			Needs []map[string]string `json:"availability"`
		}
		if err := json.Unmarshal([]byte(got["homeassistant/"+topic+"/config"]), &m); err != nil {
			t.Errorf("%s: %v", topic, err)
			continue
		}
		if want == bridge {
			if m.Needs != nil {
				t.Errorf("%s needs %v, want the bridge only", topic, m.Needs)
			}
			continue
		}
		stream := map[string]string{"topic": want, "payload_available": "connected", "payload_not_available": "disconnected"}
		if len(m.Needs) != 2 || m.Mode != "all" || m.Needs[0]["topic"] != bridge || !maps.Equal(m.Needs[1], stream) {
			t.Errorf("%s needs %s of %v, want %s too", topic, m.Mode, m.Needs, want)
		}
	}
	// These cameras do not have these; an entity from before goes away.
	for _, topic := range []string{"switch/bell_hor_flip", "number/og_spotlight_brightness", "sensor/og_sd_card_used"} {
		if payload, ok := got["homeassistant/"+topic+"/config"]; !ok || payload != "" {
			t.Errorf("%s: %q, want an empty config", topic, payload)
		}
	}
}

func TestQuickReplyButtons(t *testing.T) {
	c, got := recordingClient()
	c.camMgr = camera.NewManager(&config.Config{}, nil, nil, zerolog.Nop())
	c.gwell = nopGwell{}
	for name, model := range map[string]string{"old": "WYZEDB3", "duo": "GW_DBD", "og": "GW_GC1"} {
		c.PublishDiscovery(camera.NewCamera(wyzeapi.CameraInfo{Name: name, MAC: name, Model: model}, "hd", true, false))
	}
	for id, want := range map[string]bool{"old_quick_reply_help": true, "old_quick_reply_tone": false, "duo_quick_reply_tone": true, "og_quick_reply_help": false} {
		if raw := got["homeassistant/button/"+id+"/config"]; (raw != "") != want {
			t.Errorf("%s: %q, want a button: %v", id, raw, want)
		}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(got["homeassistant/button/duo_quick_reply_tone/config"]), &m); err != nil {
		t.Fatal(err)
	}
	if m["command_topic"] != "wyze/duo/set/quick_reply" || m["payload_press"] != "tone" || m["state_topic"] != nil {
		t.Errorf("button: %v", m)
	}
	c.RemoveDiscovery("duo")
	if raw := got["homeassistant/button/duo_quick_reply_tone/config"]; raw != "" {
		t.Errorf("the button stays after RemoveDiscovery: %s", raw)
	}
}

// replyCloud records the settings that go to the cloud.
type replyCloud struct {
	fakePowerCloud
	set []string
}

func (f *replyCloud) SetDeviceSetting(_ wyzeapi.CameraInfo, name, value string) error {
	f.set = append(f.set, name+"="+value)
	return nil
}

func TestPressCommands(t *testing.T) {
	c := testClient(camera.NewCamera(wyzeapi.CameraInfo{Name: "bell", Model: "ME_DB1"}, "hd", true, false), nil, false)
	api := &replyCloud{}
	c.cmd.Cloud = api
	got := capture(c)
	for _, retained := range []bool{true, false} {
		c.handleSetCommand(nil, fakeMessage{topic: "wyze/bell/set/quick_reply", payload: "help", retained: retained})
		c.handleSetCommand(nil, fakeMessage{topic: "wyze/bell/set/ring_chime", payload: "20", retained: retained})
	}
	settle(t, c, "bell")
	if want := []string{"quick_reply=help", "ring_chime=20"}; !slices.Equal(api.set, want) {
		t.Errorf("sent %v, want %v", api.set, want)
	}
	if g := got(); len(g) != 0 {
		t.Errorf("published %v, want no state", g)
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
