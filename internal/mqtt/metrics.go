package mqtt

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// MetricsSource is the subset of the WebUI metrics snapshot that the
// MQTT publisher needs. Subsumes what we'd otherwise recompute — we
// let the webui do the work once per tick and forward the result.
type MetricsSource interface {
	CameraCount() int
	StreamingCount() int
	IsRecording(camName string) bool
}

// PublishCameraRecording publishes a single camera's recording state.
// Called synchronously from recording.Manager's OnChange so the topic
// flips in real time.
func (c *Client) PublishCameraRecording(camName string, recording bool) {
	if !c.IsConnected() {
		return
	}
	c.publish(fmt.Sprintf("%s/%s/recording", c.topic, camName), onOffWord(recording), true)
}

// PublishBridgeMetrics publishes the bridge-wide gauge set. Called on
// the 30s metrics tick and whenever a state change touches the
// streaming count.
func (c *Client) PublishBridgeMetrics(uptimeSec, cameraCount, streamingCount, errorCount, issueCount int, recordingsBytes int64) {
	if !c.IsConnected() {
		return
	}
	prefix := c.topic + "/bridge"
	c.publish(prefix+"/uptime_s", strconv.Itoa(uptimeSec), true)
	c.publish(prefix+"/camera_count", strconv.Itoa(cameraCount), true)
	c.publish(prefix+"/streaming_count", strconv.Itoa(streamingCount), true)
	c.publish(prefix+"/error_count", strconv.Itoa(errorCount), true)
	c.publish(prefix+"/config_errors", strconv.Itoa(issueCount), true)
	c.publish(prefix+"/recordings_bytes_total", strconv.FormatInt(recordingsBytes, 10), true)
	panics, _ := json.Marshal(panicsPayload{Stats: safe.Snapshot(), ByName: safe.ByName()})
	c.publishBytes(prefix+"/panics", panics, true)
}

// RunMetricsPublisher ticks every 30s, emits the gauge set, the
// recording state, health and device list values of each camera, and
// the bridge status.
// Blocks; call from a goroutine.
// Stops when ctx ends.
//
// The IsRecording / uptime / counts arguments come as closures so the
// mqtt package doesn't have to import webui or recording. main.go
// binds them at wire-up time.
func (c *Client) RunMetricsPublisher(
	ctx context.Context,
	interval time.Duration,
	uptimeFn func() int,
	streamingCountFn func() int,
	errorCountFn func() int,
	issueCountFn func() int,
	recordingsBytesFn func() int64,
	isRecordingFn func(camName string) bool,
) {
	if interval < time.Second {
		interval = 30 * time.Second
	}
	tick := func() {
		cams := c.camMgr.Cameras()
		c.PublishBridgeMetrics(uptimeFn(), len(cams), streamingCountFn(), errorCountFn(), issueCountFn(), recordingsBytesFn())
		for _, cam := range cams {
			c.PublishCameraRecording(cam.Name(), isRecordingFn(cam.Name()))
			c.PublishCameraHealth(cam)
			c.PublishCloudInfo(cam)
		}
		c.PublishBridgeStatus()
	}
	tick() // fire once immediately so retained topics show current state on broker join
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}

// PublishBridgeDiscovery publishes the discovery message of the bridge: its
// gauges, its version, the sidecars and the control buttons.
func (c *Client) PublishBridgeDiscovery() {
	d := c.bridgeDevice()
	c.addBridgeStatus(d)
	// The bridge takes any payload.
	d.add("button", "discover", "Rediscover", map[string]any{
		"command_topic":   d.topic("discover/set"),
		"payload_press":   "PRESS",
		"icon":            "mdi:refresh",
		"entity_category": categoryConfig,
	})
	for _, s := range []struct {
		Topic, Name, Suffix, Unit, DeviceClass, StateClass, Icon string
	}{
		{"uptime_s", "Uptime", "uptime", "s", "duration", "total_increasing", "mdi:timer-outline"},
		{"camera_count", "Cameras", "cam_count", "", "", "measurement", "mdi:camera"},
		{"streaming_count", "Streaming", "streaming", "", "", "measurement", "mdi:video"},
		{"error_count", "Errored", "err_count", "", "", "measurement", "mdi:alert-circle"},
		{"config_errors", "Config Errors", "cfg_err", "", "", "measurement", "mdi:alert-octagram"},
		{"recordings_bytes_total", "Recordings Size", "rec_bytes", "B", "data_size", "measurement", "mdi:harddisk"},
	} {
		cfg := map[string]any{
			"state_topic":     d.topic(s.Topic),
			"state_class":     s.StateClass,
			"icon":            s.Icon,
			"entity_category": categoryDiagnostic,
		}
		if s.Unit != "" {
			cfg["unit_of_measurement"] = s.Unit
		}
		if s.DeviceClass != "" {
			cfg["device_class"] = s.DeviceClass
		}
		d.add("sensor", s.Suffix, s.Name, cfg)
	}
	d.publish()
}
