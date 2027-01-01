package mqtt

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
)

// PublishCameraHealth publishes whether video arrives: stream_ok
// (on/off), video (idle, live, no_video, unknown), and the last go2rtc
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
	stamp := func(t time.Time) any {
		if t.IsZero() {
			return nil
		}
		return t.UTC().Format(time.RFC3339)
	}
	data, _ := json.Marshal(map[string]any{
		"last_error":    snap.LastError,
		"last_error_at": stamp(snap.LastErrorAt),
		"last_video":    stamp(snap.LastVideo),
	})
	return onOffWord(snap.StreamOk), snap.Video.String(), string(data)
}

// addHealth registers the two health entities. They do not follow the state
// topic: they must show a camera that is registered but gets no video.
func (d *haDevice) addHealth() {
	d.add("binary_sensor", "stream_ok", "Stream OK", map[string]any{
		"state_topic":     d.topic("stream_ok"),
		"payload_on":      "on",
		"payload_off":     "off",
		"device_class":    "connectivity",
		"icon":            "mdi:video-check",
		"entity_category": categoryDiagnostic,
	})
	d.add("sensor", "video", "Video", map[string]any{
		"state_topic":           d.topic("video"),
		"json_attributes_topic": d.topic("video_attrs"),
		"device_class":          "enum",
		"options":               []string{"unknown", "idle", "live", "no_video"},
		"icon":                  "mdi:video",
		"entity_category":       categoryDiagnostic,
	})
}
