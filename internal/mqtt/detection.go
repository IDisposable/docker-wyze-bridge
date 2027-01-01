package mqtt

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// detectionHold is how long a detection sensor stays on. Wyze says when an
// event starts, not when it ends.
const detectionHold = 30 * time.Second

// Detection is what a camera saw or heard, from the Wyze event list.
type Detection struct {
	Label string    `json:"event_type"` // a label of detections, "automation" or "other"
	ID    string    `json:"id"`
	Time  time.Time `json:"time"`
	Tags  []string  `json:"tags"`
}

// detections are the labels that have a sensor of their own.
var detections = []struct{ label, name, class, icon string }{
	{"motion", "Motion", "motion", ""},
	{"sound", "Sound", "sound", ""},
	{"smoke", "Smoke Alarm", "smoke", ""},
	{"co", "CO Alarm", "carbon_monoxide", ""},
	{"person", "Person", "occupancy", "mdi:account"},
	{"pet", "Pet", "occupancy", "mdi:paw"},
	{"vehicle", "Vehicle", "occupancy", "mdi:car"},
	{"package", "Package", "occupancy", "mdi:package-variant"},
	{"doorbell", "Doorbell", "", "mdi:doorbell"},
}

// PublishDetection publishes an event of a camera, and turns the sensor of its
// label on for detectionHold. While the broker is away the event is lost: an
// event that comes late is worse than none.
func (c *Client) PublishDetection(camName string, d Detection) {
	if !c.events || !c.IsConnected() {
		return
	}
	if d.Tags == nil {
		d.Tags = []string{}
	}
	c.publishEvent(camName, "event", d)
	if d.Label == "doorbell" {
		ring := d
		ring.Label = "ring"
		c.publishEvent(camName, "ring", ring)
	}
	for _, s := range detections {
		if s.label == d.Label {
			c.holdDetection(camName, d.Label, detectionHold)
		}
	}
}

// publishEvent does not retain the event, so it does not fire again when
// Home Assistant starts.
func (c *Client) publishEvent(camName, topic string, d Detection) {
	data, _ := json.Marshal(d)
	c.publish(fmt.Sprintf("%s/%s/%s", c.topic, camName, topic), string(data), false)
}

func (c *Client) holdDetection(camName, label string, hold time.Duration) {
	topic := fmt.Sprintf("%s/%s/%s", c.topic, camName, label)
	c.detectedMu.Lock()
	defer c.detectedMu.Unlock()
	if c.detected == nil {
		c.detected = map[string]time.Time{}
	}
	c.detected[topic] = time.Now().Add(hold)
	c.publish(topic, "on", true)
	time.AfterFunc(hold, func() {
		defer safe.Recover("mqtt detection")
		c.detectedMu.Lock()
		defer c.detectedMu.Unlock()
		// A later event holds the sensor longer.
		if until, on := c.detected[topic]; on && !time.Now().Before(until) {
			delete(c.detected, topic)
			c.publish(topic, "off", true)
		}
	})
}

// publishDetections registers the event entities and the detection sensors, or
// removes them when the bridge does not read the events.
func (c *Client) publishDetections(name, mac string, info wyzeapi.CameraInfo, device map[string]any) {
	entity := func(component, suffix, label string, on bool, cfg map[string]any) {
		topic := fmt.Sprintf("%s/%s/%s_%s/config", c.dtopic, component, mac, suffix)
		if !on {
			c.publish(topic, "", true)
			return
		}
		cfg["name"] = info.Nickname + " " + label
		cfg["unique_id"] = "wyze_" + mac + "_" + suffix
		cfg["device"] = device
		c.publishDiscoveryConfig(topic, c.whenAvailable(name, false, cfg))
	}

	types := []string{"automation", "other"}
	for _, s := range detections {
		types = append(types, s.label)
		on := c.events && (s.label != "doorbell" || info.IsDoorbell())
		state := fmt.Sprintf("%s/%s/%s", c.topic, name, s.label)
		cfg := map[string]any{"state_topic": state, "payload_on": "on", "payload_off": "off"}
		if s.class != "" {
			cfg["device_class"] = s.class
		}
		if s.icon != "" {
			cfg["icon"] = s.icon
		}
		entity("binary_sensor", s.label, s.name, on, cfg)
		if on {
			c.detectedMu.Lock()
			value := "off"
			if _, active := c.detected[state]; active {
				value = "on"
			}
			c.publish(state, value, true)
			c.detectedMu.Unlock()
		}
	}
	entity("event", "event", "Event", c.events, map[string]any{
		"state_topic": fmt.Sprintf("%s/%s/event", c.topic, name),
		"event_types": types,
		"icon":        "mdi:cctv",
	})
	entity("event", "ring", "Ring", c.events && info.IsDoorbell(), map[string]any{
		"state_topic":  fmt.Sprintf("%s/%s/ring", c.topic, name),
		"event_types":  []string{"ring"},
		"device_class": "doorbell",
	})
}
