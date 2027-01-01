package mqtt

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestHADevice(t *testing.T) {
	d := (&Client{topic: "wyze"}).cameraDevice("front_door", wyzeapi.CameraInfo{
		Nickname:  "Front Door",
		Model:     "HL_CAM4",
		MAC:       "AABBCCDDEEFF",
		FWVersion: "4.52.9.4188",
	})
	want := map[string]any{
		"identifiers": []string{"wyze_AABBCCDDEEFF"}, "name": "Front Door", "model": "HL_CAM4",
		"manufacturer": "Wyze", "sw_version": "4.52.9.4188",
	}
	if !reflect.DeepEqual(d.device, want) {
		t.Errorf("device %v, want %v", d.device, want)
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
			client, published := recordingClient()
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
				found := published[topic] != ""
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
	client, published := recordingClient()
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

}
