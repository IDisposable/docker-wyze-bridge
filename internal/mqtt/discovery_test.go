package mqtt

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/rs/zerolog"
)

func TestHADevice(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{
		Nickname:  "Front Door",
		Model:     "HL_CAM4",
		MAC:       "AABBCCDDEEFF",
		FWVersion: "4.52.9.4188",
	}, "hd", true, false)

	dev := haDevice(cam)

	ids, ok := dev["identifiers"].([]string)
	if !ok || len(ids) != 1 || ids[0] != "wyze_AABBCCDDEEFF" {
		t.Errorf("identifiers = %v", dev["identifiers"])
	}
	if dev["name"] != "Front Door" {
		t.Errorf("name = %v", dev["name"])
	}
	if dev["model"] != "HL_CAM4" {
		t.Errorf("model = %v", dev["model"])
	}
	if dev["manufacturer"] != "Wyze" {
		t.Errorf("manufacturer = %v", dev["manufacturer"])
	}
	if dev["sw_version"] != "4.52.9.4188" {
		t.Errorf("sw_version = %v", dev["sw_version"])
	}
}

func TestDiscoveryConfigJSON(t *testing.T) {
	// Test that discovery config generates valid JSON
	cam := camera.NewCamera(wyzeapi.CameraInfo{
		Name:      "front_door",
		Nickname:  "Front Door",
		Model:     "HL_CAM4",
		MAC:       "AABBCCDDEEFF",
		FWVersion: "4.52.9.4188",
	}, "hd", true, false)

	device := haDevice(cam)

	config := map[string]any{
		"name":                  cam.Info.Nickname,
		"unique_id":             "wyze_" + cam.Info.MAC,
		"topic":                 "wyzebridge/front_door/thumbnail",
		"availability_topic":    "wyzebridge/front_door/state",
		"payload_available":     "connected",
		"payload_not_available": "disconnected",
		"device":                device,
	}

	data, err := json.Marshal(config)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	// Verify it round-trips
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if parsed["unique_id"] != "wyze_AABBCCDDEEFF" {
		t.Errorf("unique_id = %v", parsed["unique_id"])
	}
	if parsed["payload_available"] != "connected" {
		t.Errorf("payload_available = %v", parsed["payload_available"])
	}
}

func TestQualitySelectDiscovery(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{
		Name:     "backyard",
		Nickname: "Backyard",
		Model:    "WYZE_CAKP2JFUS",
		MAC:      "112233445566",
	}, "hd", true, false)

	device := haDevice(cam)

	config := map[string]any{
		"name":          cam.Info.Nickname + " Quality",
		"unique_id":     "wyze_112233445566_quality",
		"state_topic":   "wyzebridge/backyard/quality",
		"command_topic": "wyzebridge/backyard/set/quality",
		"options":       []string{"hd", "sd"},
		"device":        device,
	}

	data, err := json.Marshal(config)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var parsed map[string]any
	json.Unmarshal(data, &parsed)

	opts, ok := parsed["options"].([]any)
	if !ok || len(opts) != 2 {
		t.Errorf("options = %v", parsed["options"])
	}
}

func TestAudioSwitchDiscovery(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{
		Name:     "garage",
		Nickname: "Garage",
		Model:    "HL_PAN3",
		MAC:      "AABB99887766",
	}, "hd", true, false)

	device := haDevice(cam)

	config := map[string]any{
		"name":          "Garage Audio",
		"unique_id":     "wyze_AABB99887766_audio",
		"state_topic":   "wyzebridge/garage/audio",
		"command_topic": "wyzebridge/garage/set/audio",
		"payload_on":    "true",
		"payload_off":   "false",
		"state_on":      "true",
		"state_off":     "false",
		"device":        device,
	}

	data, err := json.Marshal(config)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var parsed map[string]any
	json.Unmarshal(data, &parsed)

	if parsed["payload_on"] != "true" {
		t.Errorf("payload_on = %v", parsed["payload_on"])
	}
	if parsed["state_off"] != "false" {
		t.Errorf("state_off = %v", parsed["state_off"])
	}
}

func TestLocalSettingDiscoveryRequiresTUTK(t *testing.T) {
	tests := []struct {
		name  string
		model string
		want  bool
	}{
		{"TUTK", "WYZE_CAKP2JFUS", true},
		{"WebRTC", "AN_RDB1", false},
		{"Gwell", "GW_GC1", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			published := make(map[string]string)
			client := &Client{
				topic:  "wyze",
				dtopic: "homeassistant",
				log:    zerolog.Nop(),
				publishHook: func(topic, payload string, _ bool) {
					published[topic] = payload
				},
			}
			cam := camera.NewCamera(wyzeapi.CameraInfo{
				Name:     "front_door",
				Nickname: "Front Door",
				Model:    tt.model,
				MAC:      "AABBCCDDEEFF",
			}, "hd", true, false)
			client.PublishDiscovery(cam)

			for _, suffix := range []string{"status_light", "motion_tagging", "bitrate", "fps"} {
				topic := "homeassistant/"
				if suffix == "bitrate" || suffix == "fps" {
					topic += "number/"
				} else {
					topic += "switch/"
				}
				topic += "AABBCCDDEEFF_" + suffix + "/config"
				_, found := published[topic]
				if found != tt.want {
					t.Errorf("%s discovery present = %t, want %t", suffix, found, tt.want)
				}
			}
			if tt.want {
				payload := published["homeassistant/number/AABBCCDDEEFF_bitrate/config"]
				var cfg map[string]any
				if err := json.Unmarshal([]byte(payload), &cfg); err != nil {
					t.Fatalf("bitrate config: %v", err)
				}
				if cfg["min"] != float64(1) || cfg["max"] != float64(1000) ||
					!strings.HasSuffix(cfg["command_topic"].(string), "/set/bitrate") {
					t.Errorf("bitrate config = %v", cfg)
				}
			}
		})
	}
}

// Every discovery config asks HA for an entity ID built from its
// component and unique_id.
func TestDiscoveryDefaultEntityID(t *testing.T) {
	published := make(map[string]string)
	client := &Client{
		topic:  "wyze",
		dtopic: "homeassistant",
		log:    zerolog.Nop(),
		publishHook: func(topic, payload string, _ bool) {
			published[topic] = payload
		},
	}
	client.PublishDiscovery(camera.NewCamera(wyzeapi.CameraInfo{
		Name: "basement", Nickname: "Basement Camera", Model: "GW_GC1", MAC: "GW_GC1_80482C8E1563",
	}, "hd", true, false))
	client.PublishBridgeDiscovery()

	want := map[string]string{
		"homeassistant/camera/GW_GC1_80482C8E1563/config":         "camera.wyze_gw_gc1_80482c8e1563",
		"homeassistant/switch/GW_GC1_80482C8E1563_audio/config":   "switch.wyze_gw_gc1_80482c8e1563_audio",
		"homeassistant/select/GW_GC1_80482C8E1563_quality/config": "select.wyze_gw_gc1_80482c8e1563_quality",
		"homeassistant/sensor/wyze_bridge_cam_count/config":       "sensor.wyze_bridge_cam_count",
	}
	for topic, id := range want {
		var cfg map[string]any
		if err := json.Unmarshal([]byte(published[topic]), &cfg); err != nil {
			t.Fatalf("%s: %v", topic, err)
		}
		if cfg["default_entity_id"] != id {
			t.Errorf("%s default_entity_id = %v, want %s", topic, cfg["default_entity_id"], id)
		}
	}
	for topic, payload := range published {
		if strings.HasSuffix(topic, "/config") && payload != "" && !strings.Contains(payload, `"default_entity_id"`) {
			t.Errorf("%s has no default_entity_id", topic)
		}
	}
}
