package mqtt

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
)

func TestHealthPayloads(t *testing.T) {
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	ok, video, attrs := healthPayloads(camera.Snapshot{
		Video:       camera.VideoNoVideo,
		LastError:   "wyze: connect failed: discovery timeout",
		LastErrorAt: at,
	})
	if ok != "off" || video != "no_video" {
		t.Errorf("got %s %s", ok, video)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(attrs), &m); err != nil {
		t.Fatal(err)
	}
	if m["last_error"] != "wyze: connect failed: discovery timeout" || m["last_error_at"] != "2026-12-18T10:00:00Z" || m["last_video"] != nil {
		t.Errorf("attrs: %s", attrs)
	}

	if ok, video, _ := healthPayloads(camera.Snapshot{StreamOk: true, Video: camera.VideoLive}); ok != "on" || video != "live" {
		t.Errorf("live: got %s %s", ok, video)
	}
}
