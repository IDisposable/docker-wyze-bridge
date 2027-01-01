package mqtt

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// go2rtcInfoTimeout caps one go2rtc version lookup.
const go2rtcInfoTimeout = 3 * time.Second

// sidecar is a supervised child process that MQTT reports on.
type sidecar struct {
	name    string // topic and unique_id part, e.g. "go2rtc"
	label   string // HA entity name part, e.g. "go2rtc"
	tracker *proc.Tracker
	restart func() error // nil: no restart button
	panics  bool         // the sidecar reports recovered panics
}

// panicsPayload is the recovered panic counts on MQTT.
type panicsPayload struct {
	safe.Stats
	ByName map[string]uint64 `json:"by_name,omitempty"`
}

// versionInfo is the bridge/version payload.
type versionInfo struct {
	Version        string `json:"version"`
	Go2RTCVersion  string `json:"go2rtc_version,omitempty"`
	Go2RTCRevision string `json:"go2rtc_revision,omitempty"`
}

// bridgeStatus holds the version sources and the sidecars. Set them
// before Connect.
type bridgeStatus struct {
	version    string
	go2rtcInfo func(ctx context.Context) (version, revision string, err error)
	sidecars   []sidecar

	mu     sync.Mutex
	go2rtc versionInfo // last go2rtc version that go2rtcInfo returned
}

// SetGo2RTCInfo sets the go2rtc version lookup. Call before Connect.
func (c *Client) SetGo2RTCInfo(fn func(ctx context.Context) (version, revision string, err error)) {
	c.status.go2rtcInfo = fn
}

// AddSidecar reports t on <topic>/bridge/<name> and registers HA
// entities for it. It takes the tracker's OnChange. A non-nil restart
// runs on <topic>/bridge/<name>/restart and gets a restart button.
// With panics, the payload has the per-name panic counts and HA gets a
// panic counter. Call before Connect.
func (c *Client) AddSidecar(name, label string, t *proc.Tracker, restart func() error, panics bool) {
	sc := sidecar{name: name, label: label, tracker: t, restart: restart, panics: panics}
	c.status.sidecars = append(c.status.sidecars, sc)
	t.OnChange(func(s proc.Status) { c.publishSidecar(sc, s) })
}

// PublishBridgeStatus publishes the version and the status of each
// sidecar, all retained.
func (c *Client) PublishBridgeStatus() {
	if !c.IsConnected() {
		return
	}
	data, _ := json.Marshal(c.versionInfo())
	c.publishBytes(c.topic+"/bridge/version", data, true)
	for _, sc := range c.status.sidecars {
		c.publishSidecar(sc, sc.tracker.Status())
	}
}

func (c *Client) publishSidecar(sc sidecar, s proc.Status) {
	if !c.IsConnected() {
		return
	}
	var data []byte
	if sc.panics {
		data, _ = json.Marshal(struct {
			proc.Status
			PanicsByName map[string]uint64 `json:"panics_by_name,omitempty"`
		}{s, sc.tracker.PanicsByName()})
	} else {
		data, _ = json.Marshal(s)
	}
	c.publishBytes(fmt.Sprintf("%s/bridge/%s", c.topic, sc.name), data, true)
}

// versionInfo returns the bridge version and the last known go2rtc
// version. A failed lookup keeps the last value.
func (c *Client) versionInfo() versionInfo {
	st := &c.status
	if st.go2rtcInfo != nil {
		ctx, cancel := context.WithTimeout(c.rootCtx, go2rtcInfoTimeout)
		v, r, err := st.go2rtcInfo(ctx)
		cancel()
		if err == nil && v != "" {
			st.mu.Lock()
			st.go2rtc = versionInfo{Go2RTCVersion: v, Go2RTCRevision: r}
			st.mu.Unlock()
		}
	}
	st.mu.Lock()
	out := st.go2rtc
	st.mu.Unlock()
	out.Version = st.version
	return out
}

// addBridgeStatus adds the version sensor and, for each sidecar, a problem
// sensor and a restart counter.
func (c *Client) addBridgeStatus(d *haDevice) {
	sensor := func(component, suffix, name, topic, template string, more map[string]any) {
		cfg := map[string]any{
			"state_topic":     topic,
			"value_template":  template,
			"entity_category": categoryDiagnostic,
		}
		maps.Copy(cfg, more)
		d.add(component, suffix, name, cfg)
	}
	// The counters are for the search of a fault.
	counter := func(suffix, name, topic, template, icon string, attrs bool) {
		more := map[string]any{"state_class": "total_increasing", "icon": icon, "enabled_by_default": false}
		if attrs {
			more["json_attributes_topic"] = topic
		}
		sensor("sensor", suffix, name, topic, template, more)
	}
	version := d.topic("version")
	sensor("sensor", "version", "Version", version, "{{ value_json.version }}", map[string]any{
		"json_attributes_topic": version,
		"icon":                  "mdi:tag-outline",
	})
	counter("panics", "Recovered Panics", d.topic("panics"), "{{ value_json.count }}", "mdi:bug-outline", true)
	for _, sc := range c.status.sidecars {
		topic := d.topic(sc.name)
		sensor("binary_sensor", sc.name+"_problem", sc.label+" Problem", topic, "{{ 'OFF' if value_json.healthy else 'ON' }}", map[string]any{
			"json_attributes_topic": topic,
			"device_class":          "problem",
		})
		counter(sc.name+"_restarts", sc.label+" Restarts", topic, "{{ value_json.restarts }}", "mdi:restart", true)
		if sc.panics {
			counter(sc.name+"_panics", sc.label+" Recovered Panics", topic, "{{ value_json.panics.count }}", "mdi:bug-outline", false)
		}
		if sc.restart != nil {
			d.add("button", sc.name+"_restart", sc.label+" Restart", map[string]any{
				"command_topic":   topic + "/restart",
				"payload_press":   "PRESS",
				"device_class":    "restart",
				"entity_category": categoryConfig,
			})
		}
	}
}
