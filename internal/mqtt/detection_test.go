package mqtt

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/rs/zerolog"
)

type sentMessage struct {
	topic, payload string
	retained       bool
}

func detectionClient() (*Client, func() []sentMessage) {
	var mu sync.Mutex
	var sent []sentMessage
	c := &Client{topic: "wyze", dtopic: "ha", log: zerolog.Nop(), events: true, connected: true}
	c.publishHook = func(topic, payload string, retained bool) {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, sentMessage{topic, payload, retained})
	}
	return c, func() []sentMessage {
		mu.Lock()
		defer mu.Unlock()
		out := sent
		sent = nil
		return out
	}
}

func TestPublishDetection(t *testing.T) {
	c, take := detectionClient()
	at := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	c.PublishDetection("porch", Detection{Label: "doorbell", ID: "e1", Time: at})
	want := []sentMessage{
		{"wyze/porch/event", `{"event_type":"doorbell","id":"e1","time":"2027-01-01T12:00:00Z","tags":[]}`, false},
		{"wyze/porch/ring", `{"event_type":"ring","id":"e1","time":"2027-01-01T12:00:00Z","tags":[]}`, false},
		{"wyze/porch/doorbell", "on", true},
	}
	if got := take(); !slices.Equal(got, want) {
		t.Errorf("sent %+v, want %+v", got, want)
	}

	// No sensor for these.
	c.PublishDetection("porch", Detection{Label: "automation", ID: "e2", Time: at})
	if got := take(); len(got) != 1 || got[0].topic != "wyze/porch/event" {
		t.Errorf("automation sent %+v", got)
	}

	c.connected = false
	c.PublishDetection("porch", Detection{Label: "motion", ID: "e3", Time: at})
	if got := take(); len(got) != 0 {
		t.Errorf("sent %+v with no broker", got)
	}
}

func TestDetectionSensorTurnsOff(t *testing.T) {
	c, take := detectionClient()
	on, off := sentMessage{"wyze/porch/motion", "on", true}, sentMessage{"wyze/porch/motion", "off", true}
	c.holdDetection("porch", "motion", 20*time.Millisecond)
	c.holdDetection("porch", "motion", 150*time.Millisecond)
	time.Sleep(70 * time.Millisecond)
	if got := take(); !slices.Equal(got, []sentMessage{on, on}) {
		t.Errorf("sent %+v, want on for the longer event", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	var got []sentMessage
	for len(got) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		got = take()
	}
	if !slices.Equal(got, []sentMessage{off}) {
		t.Errorf("sent %+v, want off once", got)
	}
}

func TestDetectionDiscovery(t *testing.T) {
	for _, tt := range []struct {
		model            string
		events, doorbell bool
	}{
		{"WYZE_CAKP2JFUS", true, false},
		{"GW_BE1", true, true},
		{"GW_BE1", false, false},
	} {
		c, take := detectionClient()
		c.events = tt.events
		c.PublishDiscovery(camera.NewCamera(wyzeapi.CameraInfo{Name: "porch", Nickname: "Porch", Model: tt.model, MAC: "AABB"}, "hd", true, false))
		sent := map[string]string{}
		for _, m := range take() {
			sent[m.topic] = m.payload
		}
		for topic, want := range map[string]bool{
			"ha/binary_sensor/AABB_motion/config":   tt.events,
			"ha/binary_sensor/AABB_person/config":   tt.events,
			"ha/binary_sensor/AABB_smoke/config":    tt.events,
			"ha/event/AABB_event/config":            tt.events,
			"ha/binary_sensor/AABB_doorbell/config": tt.doorbell,
			"ha/event/AABB_ring/config":             tt.doorbell,
		} {
			payload, ok := sent[topic]
			if !ok || (payload != "") != want {
				t.Errorf("%s events=%t: %s = %q, want registered %t", tt.model, tt.events, topic, payload, want)
			}
		}
		if state, want := sent["wyze/porch/motion"], map[bool]string{true: "off"}[tt.events]; state != want {
			t.Errorf("%s events=%t: motion = %q, want %q", tt.model, tt.events, state, want)
		}
		if !tt.events {
			continue
		}
		// Home Assistant refuses an event type that is not in the list.
		var cfg struct {
			Types []string `json:"event_types"`
		}
		if err := json.Unmarshal([]byte(sent["ha/event/AABB_event/config"]), &cfg); err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Fields("motion sound smoke co doorbell automation other person pet vehicle package") {
			if !slices.Contains(cfg.Types, l) {
				t.Errorf("event_types %v has no %s", cfg.Types, l)
			}
		}
	}
}

// RemoveDiscovery must remove each entity that PublishDiscovery adds.
func TestRemoveDetectionDiscovery(t *testing.T) {
	c, take := detectionClient()
	c.publishDetections("porch", "AABB", wyzeapi.CameraInfo{Model: "GW_BE1"}, nil)
	added := take()
	c.RemoveDiscovery("AABB")
	removed := take()
	for _, m := range added {
		if strings.HasSuffix(m.topic, "/config") && !slices.Contains(removed, sentMessage{m.topic, "", true}) {
			t.Errorf("%s stays in Home Assistant", m.topic)
		}
	}
}
