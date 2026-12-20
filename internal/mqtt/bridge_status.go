package mqtt

import (
	"context"
	"encoding/json"
	"fmt"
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

// publishBridgeStatusDiscovery registers the bridge status entities.
func (c *Client) publishBridgeStatusDiscovery(device map[string]any) {
	for topic, cfg := range c.bridgeStatusDiscovery(device) {
		c.publishDiscoveryConfig(topic, cfg)
	}
}

// bridgeStatusDiscovery returns the version sensor and, per sidecar, a
// problem binary_sensor and a restart counter, by discovery topic.
func (c *Client) bridgeStatusDiscovery(device map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{
		fmt.Sprintf("%s/sensor/wyze_bridge_version/config", c.dtopic): {
			"name":                  "Bridge Version",
			"unique_id":             "wyze_bridge_version",
			"state_topic":           c.topic + "/bridge/version",
			"value_template":        "{{ value_json.version }}",
			"json_attributes_topic": c.topic + "/bridge/version",
			"entity_category":       "diagnostic",
			"icon":                  "mdi:tag-outline",
			"device":                device,
		},
		fmt.Sprintf("%s/sensor/wyze_bridge_panics/config", c.dtopic): {
			"name":                  "Bridge Recovered Panics",
			"unique_id":             "wyze_bridge_panics",
			"state_topic":           c.topic + "/bridge/panics",
			"value_template":        "{{ value_json.count }}",
			"json_attributes_topic": c.topic + "/bridge/panics",
			"state_class":           "total_increasing",
			"entity_category":       "diagnostic",
			"icon":                  "mdi:bug-outline",
			"device":                device,
		},
	}
	for _, sc := range c.status.sidecars {
		topic := fmt.Sprintf("%s/bridge/%s", c.topic, sc.name)
		out[fmt.Sprintf("%s/binary_sensor/wyze_bridge_%s_problem/config", c.dtopic, sc.name)] = map[string]any{
			"name":                  "Bridge " + sc.label + " Problem",
			"unique_id":             "wyze_bridge_" + sc.name + "_problem",
			"state_topic":           topic,
			"value_template":        "{{ 'OFF' if value_json.healthy else 'ON' }}",
			"json_attributes_topic": topic,
			"device_class":          "problem",
			"entity_category":       "diagnostic",
			"device":                device,
		}
		out[fmt.Sprintf("%s/sensor/wyze_bridge_%s_restarts/config", c.dtopic, sc.name)] = map[string]any{
			"name":                  "Bridge " + sc.label + " Restarts",
			"unique_id":             "wyze_bridge_" + sc.name + "_restarts",
			"state_topic":           topic,
			"value_template":        "{{ value_json.restarts }}",
			"json_attributes_topic": topic,
			"state_class":           "total_increasing",
			"entity_category":       "diagnostic",
			"icon":                  "mdi:restart",
			"device":                device,
		}
		if sc.panics {
			out[fmt.Sprintf("%s/sensor/wyze_bridge_%s_panics/config", c.dtopic, sc.name)] = map[string]any{
				"name":            "Bridge " + sc.label + " Recovered Panics",
				"unique_id":       "wyze_bridge_" + sc.name + "_panics",
				"state_topic":     topic,
				"value_template":  "{{ value_json.panics.count }}",
				"state_class":     "total_increasing",
				"entity_category": "diagnostic",
				"icon":            "mdi:bug-outline",
				"device":          device,
			}
		}
		if sc.restart != nil {
			out[fmt.Sprintf("%s/button/wyze_bridge_%s_restart/config", c.dtopic, sc.name)] = map[string]any{
				"name":            "Bridge " + sc.label + " Restart",
				"unique_id":       "wyze_bridge_" + sc.name + "_restart",
				"command_topic":   topic + "/restart",
				"payload_press":   "PRESS",
				"device_class":    "restart",
				"entity_category": "config",
				"device":          device,
			}
		}
	}
	return out
}
