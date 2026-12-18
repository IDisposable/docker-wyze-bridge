package mqtt

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
)

func TestHealthPayloads(t *testing.T) {
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	ok, video, attrs := healthPayloads(camera.Snapshot{
		Video:       camera.VideoNoVideo,
		LastError:   "wyze: connect failed: discovery timeout",
		LastErrorAt: at,
	})
	if ok != "OFF" || video != "no_video" {
		t.Errorf("got %s %s", ok, video)
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(attrs), &m); err != nil {
		t.Fatal(err)
	}
	if m["last_error"] != "wyze: connect failed: discovery timeout" || m["last_error_at"] != "2026-12-18T10:00:00Z" || m["last_video"] != nil {
		t.Errorf("attrs: %s", attrs)
	}

	if ok, video, _ := healthPayloads(camera.Snapshot{StreamOk: true, Video: camera.VideoLive}); ok != "ON" || video != "live" {
		t.Errorf("live: got %s %s", ok, video)
	}
}

func TestHealthDiscovery(t *testing.T) {
	c := &Client{topic: "wyzebridge", dtopic: "homeassistant"}
	cfgs := c.healthDiscovery("front_door", "AABBCCDDEEFF", "Front Door", map[string]interface{}{})
	bin, ok := cfgs["homeassistant/binary_sensor/AABBCCDDEEFF_stream_ok/config"]
	if !ok || bin["state_topic"] != "wyzebridge/front_door/stream_ok" {
		t.Errorf("stream_ok config: %v", cfgs)
	}
	sen, ok := cfgs["homeassistant/sensor/AABBCCDDEEFF_video/config"]
	if !ok || sen["json_attributes_topic"] != "wyzebridge/front_door/video_attrs" {
		t.Errorf("video config: %v", cfgs)
	}
	for topic, cfg := range cfgs {
		if _, has := cfg["availability_topic"]; has {
			t.Errorf("%s: health entities must not follow the state topic", topic)
		}
		opts, _ := cfg["options"].([]string)
		if strings.Contains(topic, "_video/") && len(opts) != 4 {
			t.Errorf("video options: %v", opts)
		}
	}
}
