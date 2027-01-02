package mqtt

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/rs/zerolog"
)

// byEntity gives put each message, and for a device discovery message also one
// for each entity at <dtopic>/<component>/<MAC>_<suffix>/config. The payload
// of an entity that goes away is empty.
func byEntity(dtopic string, put func(topic, payload string, retained bool)) func(topic, payload string, retained bool) {
	sent := map[string][]string{}
	return func(topic, payload string, retained bool) {
		put(topic, payload, retained)
		device, ok := strings.CutPrefix(topic, dtopic+"/device/")
		if !ok {
			return
		}
		device = strings.TrimSuffix(device, "/config")
		id := device
		if payload == "" {
			for _, t := range sent[device] {
				put(t, "", retained)
			}
			return
		}
		var msg struct {
			Entities map[string]map[string]any `json:"cmps"`
		}
		if err := json.Unmarshal([]byte(payload), &msg); err != nil {
			panic(err)
		}
		if id != "wyze_bridge" {
			id = strings.TrimPrefix(id, "wyze_")
		}
		for key, cfg := range msg.Entities {
			component := cfg["p"].(string)
			t := dtopic + "/" + component + "/" + id + strings.TrimPrefix(key, component) + "/config"
			var data []byte
			if len(cfg) > 1 {
				data, _ = json.Marshal(cfg)
			}
			sent[device] = append(sent[device], t)
			put(t, string(data), retained)
		}
	}
}

// allCameras is a camera of each kind of route, with all that is optional.
func allCameras() []*camera.Camera {
	rssi, signal := -58, 3
	var cams []*camera.Camera
	for name, model := range map[string]string{
		"v3": "WYZE_CAKP2JFUS", "v4": "HL_CAM4", "pan": "HL_PAN3", "bell": "WYZEDB3", "duo": "GW_DBD", "og": "GW_GC1",
		"lite": "GW_PANOG", "pro": "GW_BE1", "bulb": "HL_BCP", "pan4": "HL_PAN4", "solar": "ME_WCO3", "lake": "ME_DB1",
		"flood": "LD_CFP", "lamp": "HL_BC", "new": "HL_NEW",
	} {
		info := wyzeapi.CameraInfo{Name: name, Nickname: "My " + name, MAC: "AA" + name, Model: model, LanIP: "10.0.0.2", P2PID: "uid", RSSI: &rssi, SignalStrength: &signal}
		if name == "v3" {
			info.Dongle = "HL_CGDC"
		}
		cams = append(cams, camera.NewCamera(info, "hd", true, false))
	}
	return cams
}

// fullClient has each optional function on.
func fullClient(t *testing.T) *Client {
	t.Helper()
	c := NewClient(t.Context(), Config{Topic: "wyze", DiscoveryTopic: "ha", Version: "5.15.0", Events: true},
		camera.NewManager(&config.Config{SplitLenses: true}, nil, nil, zerolog.Nop()), nil, "10.0.0.9", zerolog.Nop())
	c.SetCameraControl(&fakeControl{}, true)
	c.SetGwellControl(&fakeGwellControl{})
	c.SetLakeControl(&fakeLakeControl{})
	c.AllowGarageDoor(true)
	c.holdDiscovery.Store(false)
	c.connected = true
	for _, cam := range allCameras() {
		c.camMgr.InjectCamera(cam.Name(), cam)
		c.irRange.Store(cam.Name(), true)
		c.nightTrigger.Store(cam.Name(), true)
		if cam.UsesTUTK() {
			c.card.Store(cam.Name(), true)
			c.cardUsed.Store(cam.Name(), true)
		}
	}
	return c
}

// What Home Assistant asks of a device message: dev, o and cmps, a platform
// for each entity and a unique_id for each one that is not removed.
func TestDeviceDiscovery(t *testing.T) {
	c := fullClient(t)
	got := map[string]string{}
	c.publishHook = func(topic, payload string, retained bool) {
		if strings.HasPrefix(topic, "ha/") && !retained {
			t.Errorf("%s is not retained", topic)
		}
		got[topic] = payload
	}
	c.PublishAllDiscovery()
	ids := map[string]string{}
	devices := 0
	for topic, payload := range got {
		if !strings.HasPrefix(topic, "ha/") {
			continue
		}
		devices++
		var msg struct {
			Device struct {
				IDs  []string `json:"identifiers"`
				Name string   `json:"name"`
			} `json:"dev"`
			Origin struct {
				Name    string `json:"name"`
				Version string `json:"sw_version"`
				URL     string `json:"support_url"`
			} `json:"o"`
			Availability []map[string]string       `json:"availability"`
			Entities     map[string]map[string]any `json:"cmps"`
		}
		if err := json.Unmarshal([]byte(payload), &msg); err != nil {
			t.Fatal(err)
		}
		if len(msg.Device.IDs) != 1 || topic != "ha/device/"+msg.Device.IDs[0]+"/config" {
			t.Errorf("%s: identifiers %v", topic, msg.Device.IDs)
		}
		if msg.Origin.Name == "" || msg.Origin.Version != "5.15.0" || !strings.HasPrefix(msg.Origin.URL, "https://") {
			t.Errorf("%s: origin %+v", topic, msg.Origin)
		}
		if len(msg.Availability) != 1 || msg.Availability[0]["topic"] != "wyze/bridge/state" {
			t.Errorf("%s: availability %v", topic, msg.Availability)
		}
		for key, cfg := range msg.Entities {
			component, _ := cfg["p"].(string)
			if component == "" || !strings.HasPrefix(key, component) {
				t.Errorf("%s %s: platform %q", topic, key, component)
			}
			if len(cfg) == 1 {
				continue
			}
			uid, _ := cfg["unique_id"].(string)
			if other := ids[component+uid]; uid == "" || other != "" {
				t.Errorf("%s %s: unique_id %q, also %s", topic, key, uid, other)
			}
			ids[component+uid] = topic
			if name, _ := cfg["name"].(string); strings.Contains(name, msg.Device.Name) || name == "" && key != "camera" {
				t.Errorf("%s %s: name %q", topic, key, name)
			}
			if cfg["default_entity_id"] != EntityID(component, uid) {
				t.Errorf("%s %s: default_entity_id %v", topic, key, cfg["default_entity_id"])
			}
			if _, ok := cfg["availability_topic"]; ok {
				t.Errorf("%s %s: availability_topic beside the availability of the device", topic, key)
			}
			for _, field := range []string{"payload_on", "payload_off", "state_on", "state_off"} {
				v, ok := cfg[field].(string)
				if ok && !slices.Contains([]string{"on", "off", "start", "stop", "connected", "disconnected", "open", "closed"}, v) {
					t.Errorf("%s %s: %s %q", topic, key, field, v)
				}
			}
			if cat, ok := cfg["entity_category"]; ok && component == "camera" {
				t.Errorf("%s %s: category %v", topic, key, cat)
			}
		}
	}
	if devices != len(allCameras())+1 {
		t.Errorf("%d device messages", devices)
	}
}

func TestMigrateDiscovery(t *testing.T) {
	c := fullClient(t)
	c.holdDiscovery.Store(true)
	c.oldDiscovery = func() []string { return []string{"ha/switch/AAv3_audio/config", "ha/camera/gone/config"} }
	var sent []sentMessage
	c.publishHook = func(topic, payload string, retained bool) {
		if strings.HasPrefix(topic, "ha/") {
			sent = append(sent, sentMessage{topic, payload, retained})
		}
	}

	// A camera that the bridge finds before the migration waits for it.
	c.PublishDiscovery(c.camMgr.Cameras()[0])
	if len(sent) != 0 {
		t.Fatalf("sent %v before the migration", sent)
	}

	c.migrateDiscovery()
	const ask = `{"migrate_discovery": true}`
	n := len(sent)
	if n != 2+len(allCameras())+1+2 {
		t.Fatalf("sent %d messages", n)
	}
	for i, topic := range c.oldDiscovery() {
		if sent[i] != (sentMessage{topic, ask, false}) {
			t.Errorf("message %d: %+v", i, sent[i])
		}
		if end := sent[n-2+i]; end != (sentMessage{topic, "", true}) {
			t.Errorf("message %d: %+v", n-2+i, end)
		}
	}
	for _, m := range sent[2 : n-2] {
		if !strings.HasPrefix(m.topic, "ha/device/") || m.payload == "" {
			t.Errorf("between the steps: %+v", m)
		}
	}

	// The next connect does not look again.
	sent = nil
	c.migrateDiscovery()
	if len(sent) != len(allCameras())+1 {
		t.Errorf("sent %d messages at the next connect", len(sent))
	}
}

func TestIsOldDiscovery(t *testing.T) {
	c := &Client{topic: "wyze", dtopic: "ha"}
	for _, tt := range []struct {
		topic, payload string
		want           bool
	}{
		{"ha/switch/AABB_audio/config", `{"unique_id":"wyze_AABB_audio","state_topic":"wyze/v3/audio"}`, true},
		{"ha/camera/AABB/config", `{"unique_id":"wyze_AABB","topic":"wyze/v3/thumbnail"}`, true},
		{"ha/button/AABB_reboot/config", `{"unique_id":"wyze_AABB_reboot","command_topic":"wyze/v3/power/set"}`, true},
		{"ha/switch/AABB_audio/config", `{"unique_id":"wyze_AABB_audio","state_topic":"wyze2/v3/audio"}`, false},
		{"ha/switch/lamp/config", `{"unique_id":"lamp","state_topic":"wyze/v3/audio"}`, false},
		{"ha/device/wyze_AABB/config", `{"dev":{},"cmps":{}}`, false},
		{"ha/switch/x/config", `not JSON`, false},
		{"ha/switch/x/config", ``, false},
	} {
		if got := c.isOldDiscovery(tt.topic, []byte(tt.payload)); got != tt.want {
			t.Errorf("%s %s: %v", tt.topic, tt.payload, got)
		}
	}
}

func TestBirthMessage(t *testing.T) {
	c := fullClient(t)
	sent := make(chan string, 4096)
	c.publishHook = func(topic, _ string, _ bool) { sent <- topic }
	c.handleBirth(nil, fakeMessage{topic: "homeassistant/status", payload: "offline"})
	c.handleBirth(nil, fakeMessage{topic: "homeassistant/status", payload: "online", retained: true})
	if len(sent) != 0 {
		t.Fatalf("sent %d messages", len(sent))
	}
	c.handleBirth(nil, fakeMessage{topic: "homeassistant/status", payload: "online"})
	for topic := range sent {
		if topic == "ha/device/wyze_bridge/config" {
			return
		}
	}
}
