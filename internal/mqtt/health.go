package mqtt

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
)

// PublishCameraHealth publishes whether video arrives: stream_ok
// (ON/OFF), video (idle, live, no_video, unknown), and the last go2rtc
// error with the times as attributes. The state topic says only whether
// go2rtc accepted the stream.
func (c *Client) PublishCameraHealth(cam *camera.Camera) {
	if !c.IsConnected() {
		return
	}
	ok, video, attrs := healthPayloads(cam.Snapshot())
	name := cam.Name()
	c.publish(fmt.Sprintf("%s/%s/stream_ok", c.topic, name), ok, true)
	c.publish(fmt.Sprintf("%s/%s/video", c.topic, name), video, true)
	c.publish(fmt.Sprintf("%s/%s/video_attrs", c.topic, name), attrs, true)
}

func healthPayloads(snap camera.Snapshot) (streamOk, video, attrs string) {
	streamOk = "OFF"
	if snap.StreamOk {
		streamOk = "ON"
	}
	stamp := func(t time.Time) interface{} {
		if t.IsZero() {
			return nil
		}
		return t.UTC().Format(time.RFC3339)
	}
	data, _ := json.Marshal(map[string]interface{}{
		"last_error":    snap.LastError,
		"last_error_at": stamp(snap.LastErrorAt),
		"last_video":    stamp(snap.LastVideo),
	})
	return streamOk, snap.Video.String(), string(data)
}

// healthDiscovery is the HA discovery for the two health entities.
// They have no availability topic: they must show a camera that is
// registered but gets no video.
func (c *Client) healthDiscovery(name, mac, nickname string, device map[string]interface{}) map[string]map[string]interface{} {
	return map[string]map[string]interface{}{
		fmt.Sprintf("%s/binary_sensor/%s_stream_ok/config", c.dtopic, mac): {
			"name":         nickname + " Stream OK",
			"unique_id":    "wyze_" + mac + "_stream_ok",
			"state_topic":  fmt.Sprintf("%s/%s/stream_ok", c.topic, name),
			"payload_on":   "ON",
			"payload_off":  "OFF",
			"device_class": "connectivity",
			"icon":         "mdi:video-check",
			"device":       device,
		},
		fmt.Sprintf("%s/sensor/%s_video/config", c.dtopic, mac): {
			"name":                  nickname + " Video",
			"unique_id":             "wyze_" + mac + "_video",
			"state_topic":           fmt.Sprintf("%s/%s/video", c.topic, name),
			"json_attributes_topic": fmt.Sprintf("%s/%s/video_attrs", c.topic, name),
			"device_class":          "enum",
			"options":               []string{"unknown", "idle", "live", "no_video"},
			"icon":                  "mdi:video",
			"device":                device,
		},
	}
}
