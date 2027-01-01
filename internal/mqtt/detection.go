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

// addDetections registers the event entities and the detection sensors, or
// removes them when the bridge does not read the events.
func (d *haDevice) addDetections(on bool, info wyzeapi.CameraInfo) {
	types := []string{"automation", "other"}
	for _, s := range detections {
		types = append(types, s.label)
		if !on || s.label == "doorbell" && !info.IsDoorbell() {
			d.remove("binary_sensor", s.label)
			continue
		}
		cfg := map[string]any{"state_topic": d.topic(s.label), "payload_on": "on", "payload_off": "off"}
		if s.class != "" {
			cfg["device_class"] = s.class
		}
		if s.icon != "" {
			cfg["icon"] = s.icon
		}
		d.add("binary_sensor", s.label, s.name, cfg)
	}
	if on {
		d.add("event", "event", "Event", map[string]any{
			"state_topic": d.topic("event"),
			"event_types": types,
			"icon":        "mdi:cctv",
		})
	} else {
		d.remove("event", "event")
	}
	if on && info.IsDoorbell() {
		d.add("event", "ring", "Ring", map[string]any{
			"state_topic":  d.topic("ring"),
			"event_types":  []string{"ring"},
			"device_class": "doorbell",
		})
	} else {
		d.remove("event", "ring")
	}
}

// publishDetectionStates gives each detection sensor a state, so that Home
// Assistant does not show it as unknown until its first event.
func (c *Client) publishDetectionStates(name string, info wyzeapi.CameraInfo) {
	if !c.events {
		return
	}
	c.detectedMu.Lock()
	defer c.detectedMu.Unlock()
	for _, s := range detections {
		if s.label == "doorbell" && !info.IsDoorbell() {
			continue
		}
		topic := fmt.Sprintf("%s/%s/%s", c.topic, name, s.label)
		_, active := c.detected[topic]
		c.publish(topic, onOffWord(active), true)
	}
}
