package mqtt

import (
	"bytes"
	"context"
	"flag"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
)

var update = flag.Bool("update", false, "write DOCS/asyncapi.yaml")

const asyncAPIFile = "../../DOCS/asyncapi.yaml"

// apiTopic is one topic below MQTT_TOPIC.
type apiTopic struct {
	path    string // below {topic}
	summary string
	payload map[string]any
	command bool // the bridge receives it
	event   bool // not retained
}

func words(values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values}
}

func integer(limits ...int) map[string]any {
	out := map[string]any{"type": "integer"}
	if len(limits) == 2 {
		out["minimum"], out["maximum"] = limits[0], limits[1]
	}
	return out
}

func text(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

// object is a JSON payload. A name that ends in "?" is not always there.
func object(fields map[string]any) map[string]any {
	properties, required := map[string]any{}, []string{}
	for name, schema := range fields {
		name, optional := strings.CutSuffix(name, "?")
		properties[name] = schema
		if !optional {
			required = append(required, name)
		}
	}
	slices.Sort(required)
	return map[string]any{"type": "object", "properties": properties, "required": required}
}

// apiTopics are the topics of the bridge. The settings come from
// camcmd.Controls.
func apiTopics() []apiTopic {
	onOff, press, str, truth := words("on", "off"), text("Any payload."), map[string]any{"type": "string"}, map[string]any{"type": "boolean"}
	stamp := map[string]any{"type": []string{"string", "null"}, "format": "date-time"}
	counts := map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "integer"}}
	event := func(types ...string) map[string]any {
		return object(map[string]any{
			"event_type": words(types...), "id": str, "time": map[string]any{"type": "string", "format": "date-time"},
			"tags": map[string]any{"type": "array", "items": str},
		})
	}
	sidecar := object(map[string]any{
		"healthy": truth, "problem?": str, "restarts": integer(), "last_restart_reason?": str, "last_restart_at?": stamp,
		"panics": map[string]any{"type": "object"}, "panics_by_name?": counts,
	})
	points := map[string]any{"type": "array", "items": object(map[string]any{"vertical": integer(), "horizontal": integer(), "time?": integer()})}

	topics := []apiTopic{
		{path: "bridge/state", summary: "Bridge state. The broker sends offline when the connection ends", payload: words("online", "offline")},
		{path: "bridge/uptime_s", summary: "Seconds since the bridge started", payload: integer()},
		{path: "bridge/camera_count", summary: "Number of cameras", payload: integer()},
		{path: "bridge/streaming_count", summary: "Number of cameras that stream", payload: integer()},
		{path: "bridge/error_count", summary: "Number of cameras with an error", payload: integer()},
		{path: "bridge/config_errors", summary: "Number of configuration errors", payload: integer()},
		{path: "bridge/recordings_bytes_total", summary: "Size of the recordings in bytes", payload: integer()},
		{path: "bridge/panics", summary: "Panics that the bridge recovered from", payload: object(map[string]any{"count": integer(), "last?": str, "last_at?": stamp, "by_name?": counts})},
		{path: "bridge/version", summary: "Versions", payload: object(map[string]any{"version": str, "go2rtc_version?": str, "go2rtc_revision?": str})},
		{path: "bridge/go2rtc", summary: "Status of go2rtc. Not with GO2RTC_URL", payload: sidecar},
		{path: "bridge/gwell_proxy", summary: "Status of gwell-proxy, when it runs", payload: sidecar},
		{path: "bridge/discover/set", summary: "Read the camera list again", payload: press, command: true},
		{path: "bridge/go2rtc/restart", summary: "Restart go2rtc. Not with GO2RTC_URL", payload: press, command: true},
		{path: "bridge/gwell_proxy/restart", summary: "Restart gwell-proxy", payload: press, command: true},

		{path: "{cam}/state", summary: "Stream state", payload: words("connected", "disconnected")},
		{path: "{cam}/state/set", summary: "Start or stop the stream", payload: words("start", "stop"), command: true},
		{path: "{cam}/power", summary: "Power state of the camera", payload: onOff},
		{path: "{cam}/power/set", summary: "Turn the camera on or off, or restart it", payload: words("on", "off", "restart"), command: true},
		{path: "{cam}/recording", summary: "Recording by the bridge", payload: onOff},
		{path: "{cam}/record/set", summary: "Start or stop the recording", payload: onOff, command: true},
		{path: "{cam}/quality", summary: "Stream quality", payload: words("hd", "sd")},
		{path: "{cam}/set/quality", summary: "Set the stream quality. The stream reconnects", payload: words("hd", "sd"), command: true},
		{path: "{cam}/audio", summary: "Sound in the stream", payload: onOff},
		{path: "{cam}/set/audio", summary: "Turn the sound of the stream on or off", payload: onOff, command: true},
		{path: "{cam}/net_mode", summary: "Network path", payload: words("lan")},
		{path: "{cam}/stream_ok", summary: "on while the stream is healthy. An idle stream is healthy", payload: onOff},
		{path: "{cam}/video", summary: "Whether video arrives", payload: words("unknown", "idle", "live", "no_video")},
		{path: "{cam}/video_attrs", summary: "Last error and last video", payload: object(map[string]any{"last_error": str, "last_error_at": stamp, "last_video": stamp})},
		{path: "{cam}/camera_info", summary: "Camera data", payload: object(map[string]any{"ip": str, "model": str, "fw_version": str, "mac": str})},
		{path: "{cam}/stream_info", summary: "Stream addresses", payload: object(map[string]any{"rtsp_url": str, "webrtc_url": str, "hls_url": str, "rtsp_sub_url?": str, "rtsp_lens1_url?": str, "rtsp_lens2_url?": str})},
		{path: "{cam}/capabilities", summary: "The controls that the camera has", payload: object(map[string]any{
			"model": str,
			"controls": map[string]any{"type": "array", "items": object(map[string]any{
				"property": str, "label": str, "type": words("switch", "select", "number", "color", "command"),
				"values?": map[string]any{"type": "array", "items": str}, "min?": integer(), "max?": integer(), "step?": integer(), "unit?": str,
				"state_topic?": str, "command_topic": str,
			})},
		})},
		{path: "{cam}/thumbnail", summary: "Last snapshot, a JPEG image. {cam}_lens1 and {cam}_lens2 are the lenses of a camera with two", payload: map[string]any{"type": "string", "format": "binary"}},
		{path: "{cam}/wifi", summary: "Wi-Fi signal, unit not known", payload: integer()},
		{path: "{cam}/rssi", summary: "Wi-Fi signal in dBm", payload: integer()},
		{path: "{cam}/battery", summary: "Battery level in percent", payload: integer(0, 100)},
		{path: "{cam}/charging", summary: "Whether the battery charges", payload: onOff},
		{path: "{cam}/power_source", summary: "Number of the power source", payload: integer()},
		{path: "{cam}/sd_card", summary: "microSD card state", payload: words("ready", "none", "error", "formatting")},
		{path: "{cam}/sd_card_used", summary: "microSD card use in percent", payload: integer(0, 100)},
		{path: "{cam}/sd_card_total", summary: "microSD card size: MiB on a TUTK camera, unit not known on the others", payload: integer()},
		{path: "{cam}/res", summary: "Resolution code of the camera", payload: integer()},

		{path: "{cam}/snapshot/take", summary: "Take a snapshot", payload: press, command: true},
		{path: "{cam}/stream/restart", summary: "Connect the stream again. The camera keeps running", payload: press, command: true},
		{path: "{cam}/{property}/get", summary: "Read a property and publish it on its state topic. It can wake a battery camera", payload: press, command: true},
		{path: "{cam}/set/take_photo", summary: "Save a photo on the microSD card", payload: press, command: true},

		{path: "{cam}/cruise_point", summary: "Last waypoint that the camera moved to", payload: integer(1, 4)},
		{path: "{cam}/set/cruise_point", summary: "Move to a waypoint", payload: integer(1, 4), command: true},
		{path: "{cam}/cruise_points", summary: "Waypoints in the camera", payload: points},
		{path: "{cam}/set/cruise_points", summary: "Write the waypoints", payload: points, command: true},
		{path: "{cam}/set/rotary_step", summary: "Turn by one step", payload: words("left", "right", "up", "down"), command: true},
		{path: "{cam}/set/rotary_action", summary: "Turn with a speed", payload: text("left, right, up or down, and a speed of 0 to 255 after a comma, such as left,50."), command: true},
		{path: "{cam}/set/rotary_degree", summary: "Turn by an angle", payload: text("horizontal,vertical in degrees, and a speed of 0 to 255 after a second comma."), command: true},
		{path: "{cam}/set/ptz_position", summary: "Move to a position", payload: text("vertical,horizontal: 0 to 40 and 0 to 350."), command: true},
		{path: "{cam}/set/reset_rotation", summary: "Move to the home position", payload: press, command: true},
	}
	types := []string{"automation", "other"}
	for _, d := range detections {
		types = append(types, d.label)
		topics = append(topics, apiTopic{path: "{cam}/" + d.label, summary: d.name + ": on for 30 s after an event", payload: onOff})
	}
	topics = append(topics,
		apiTopic{path: "{cam}/event", summary: "Event of the camera", payload: event(types...), event: true},
		apiTopic{path: "{cam}/ring", summary: "Press on the doorbell button", payload: event("ring"), event: true})

	for _, ctl := range camcmd.Controls {
		name, values := ctl.Property, optionValues(ctl.Options)
		if name == "siren" {
			name = "alarm"
		}
		summary := ctl.Label
		if ctl.Unit != "" {
			summary += " in " + ctl.Unit
		}
		payload := words(values...)
		switch {
		case ctl.Color:
			payload = map[string]any{"type": "string", "pattern": "^#[0-9a-f]{6}$"}
		case ctl.Max > 0:
			payload = integer(ctl.Min, ctl.Max)
		}
		topics = append(topics, apiTopic{path: "{cam}/set/" + name, summary: summary, payload: payload, command: true})
		if name == "garage_door" {
			payload = words("open", "closed", "opening", "closing")
		}
		if !ctl.Press {
			topics = append(topics, apiTopic{path: "{cam}/" + name, summary: summary, payload: payload})
		}
	}
	return topics
}

func asyncAPI() ([]byte, error) {
	parameters := map[string]map[string]any{
		"topic":    {"description": "MQTT_TOPIC of the bridge.", "default": "wyzebridge"},
		"cam":      {"description": "Name of the camera in lowercase, with _ for a space."},
		"property": {"description": "Name of a state topic of the camera, or param_info for all settings."},
	}
	channels, operations := map[string]any{}, map[string]any{}
	placeholder := regexp.MustCompile(`\{(\w+)\}`)
	for _, t := range apiTopics() {
		id := strings.NewReplacer("{cam}", "camera", "{", "", "}", "", "/", "_").Replace(t.path)
		used := map[string]any{}
		for _, m := range placeholder.FindAllStringSubmatch("{topic}/"+t.path, -1) {
			used[m[1]] = map[string]any{"$ref": "#/components/parameters/" + m[1]}
		}
		contentType := "text/plain"
		switch {
		case t.payload["format"] == "binary":
			contentType = "image/jpeg"
		case t.payload["type"] == "object" || t.payload["type"] == "array":
			contentType = "application/json"
		}
		channels[id] = map[string]any{
			"address": "{topic}/" + t.path, "description": t.summary + ".", "parameters": used,
			"messages": map[string]any{"value": map[string]any{"contentType": contentType, "payload": t.payload}},
		}
		action, verb := "send", "publish_"
		if t.command {
			action, verb = "receive", "command_"
		}
		operation := map[string]any{"action": action, "channel": map[string]any{"$ref": "#/channels/" + id}}
		mqtt := map[string]any{"qos": 1}
		if !t.command {
			mqtt["retain"] = !t.event
		}
		operation["bindings"] = map[string]any{"mqtt": mqtt}
		operations[verb+id] = operation
	}
	var out bytes.Buffer
	out.WriteString("# Made from the code. To write it again:\n# go test ./internal/mqtt -run TestAsyncAPI -update\n")
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	err := enc.Encode(struct {
		AsyncAPI   string         `yaml:"asyncapi"`
		Info       map[string]any `yaml:"info"`
		Servers    map[string]any `yaml:"servers"`
		Channels   map[string]any `yaml:"channels"`
		Operations map[string]any `yaml:"operations"`
		Components map[string]any `yaml:"components"`
	}{
		"3.0.0",
		map[string]any{
			"title": "Docker Wyze Bridge MQTT", "version": "2.0.0",
			"license":      map[string]any{"name": "AGPL-3.0"},
			"externalDocs": map[string]any{"url": repoURL + "/blob/main/DOCS/MQTT_SPEC.md"},
			"description": "The topics that the bridge publishes (send) and subscribes to (receive). " +
				"A camera has only the topics of the functions that it has: {cam}/capabilities lists its controls. " +
				"Each on / off command also takes true / false, 1 / 2 and 0. " +
				"For hor_flip and ver_flip, 1 is the normal picture and 2 is the flipped picture.",
		},
		map[string]any{"broker": map[string]any{
			"host": "{host}:1883", "protocol": "mqtt", "description": "MQTT_HOST and MQTT_PORT of the bridge.",
			"variables": map[string]any{"host": map[string]any{"default": "homeassistant.local"}},
		}},
		channels, operations,
		map[string]any{"parameters": parameters},
	})
	return out.Bytes(), err
}

// DOCS/asyncapi.yaml agrees with the code.
func TestAsyncAPI(t *testing.T) {
	want, err := asyncAPI()
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile(asyncAPIFile, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(asyncAPIFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), want) {
		t.Error("DOCS/asyncapi.yaml is old; run: go test ./internal/mqtt -run TestAsyncAPI -update")
	}
}

// The bridge publishes only topics and values of the file.
func TestAsyncAPI_HasEachTopic(t *testing.T) {
	c := fullClient(t)
	states := map[string]apiTopic{}
	commands := map[string]bool{}
	for _, topic := range apiTopics() {
		if topic.command {
			commands[topic.path] = true
			continue
		}
		if _, ok := states[topic.path]; ok {
			t.Errorf("%s is there two times", topic.path)
		}
		states[topic.path] = topic
	}
	path := func(topic string) string {
		parts := strings.SplitN(strings.TrimPrefix(topic, "wyze/"), "/", 2)
		if parts[0] != "bridge" {
			parts[0] = "{cam}"
		}
		return strings.Join(parts, "/")
	}
	seen := map[string]bool{}
	c.publishHook = func(topic, payload string, retained bool) {
		if strings.HasPrefix(topic, "ha/") {
			return
		}
		p := path(topic)
		seen[p] = true
		def, ok := states[p]
		if !ok {
			t.Errorf("%s is not in the file", topic)
			return
		}
		if retained == def.event {
			t.Errorf("%s: retained is %v", topic, retained)
		}
		if values, ok := def.payload["enum"].([]string); ok && !slices.Contains(values, payload) {
			t.Errorf("%s: %q is not one of %v", topic, payload, values)
		}
		if p == "{cam}/capabilities" {
			for _, m := range regexp.MustCompile(`"(state|command)_topic":"([^"]+)"`).FindAllStringSubmatch(payload, -1) {
				if p := path(m[2]); m[1] == "command" && !commands[p] || m[1] == "state" && states[p].path == "" {
					t.Errorf("%s: %s is not in the file", topic, m[2])
				}
			}
		}
	}
	c.status.go2rtcInfo = func(context.Context) (string, string, error) { return "1", "2", nil }
	for _, name := range []string{"go2rtc", "gwell_proxy"} {
		c.AddSidecar(name, name, &proc.Tracker{}, nil, true)
	}
	c.PublishBridgeState(true)
	c.PublishBridgeStatus()
	c.PublishBridgeMetrics(1, 2, 3, 4, 5, 6)
	c.announce()
	for _, cam := range c.camMgr.Cameras() {
		name := cam.Name()
		c.PublishCameraHealth(cam)
		c.PublishCameraRecording(name, true)
		c.PublishThumbnail(name, nil)
		c.publishCruisePoints(name, nil)
		c.publishValues(name, camcmd.ParamValues(map[string]any{"8": "1", "26": "2"}))
		for _, d := range []string{"automation", "other", "motion", "doorbell"} {
			c.PublishDetection(name, Detection{Label: d, Time: time.Now()})
		}
	}
	for _, ctl := range camcmd.Controls {
		raw := "1"
		if len(ctl.Options) > 0 {
			raw = ctl.Options[0].Value
		} else if ctl.Color {
			raw = "#ff0000"
		} else if ctl.Min > 1 {
			raw = "2700"
		}
		if v, ok := camcmd.Parse(ctl.Property, raw); !ok {
			t.Errorf("%s refuses %q", ctl.Property, raw)
		} else if !ctl.Press && ctl.Property != "siren" {
			c.PublishProperty("pan", ctl.Property, v)
		}
	}
	if len(seen) < 60 {
		t.Errorf("only %d topics were published", len(seen))
	}
}
