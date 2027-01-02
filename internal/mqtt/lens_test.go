package mqtt

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/rs/zerolog"
)

func TestLensEntities(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "yard", Nickname: "Yard", Model: "GW_DUO", MAC: "AABBCCDDEEFF", LanIP: "10.0.0.2"}, "hd", true, false)
	cfg := &config.Config{SplitLenses: true}
	mgr := camera.NewManager(cfg, nil, nil, zerolog.Nop())
	mgr.InjectCamera("yard", cam)
	c := NewClient(context.Background(), Config{Topic: "wyze", DiscoveryTopic: "ha"}, mgr, nil, "10.0.0.9", zerolog.Nop())
	sent := map[string]string{}
	c.holdDiscovery.Store(false)
	c.publishHook = byEntity("ha", func(topic, payload string, _ bool) { sent[topic] = payload })

	c.PublishDiscovery(cam)
	var disc struct {
		Name     string `json:"name"`
		UniqueID string `json:"unique_id"`
		Topic    string `json:"topic"`
	}
	if err := json.Unmarshal([]byte(sent["ha/camera/AABBCCDDEEFF_lens2/config"]), &disc); err != nil {
		t.Fatalf("lens 2 discovery: %v", err)
	}
	if disc.Name != "Lens 2" || disc.UniqueID != "wyze_AABBCCDDEEFF_lens2" || disc.Topic != "wyze/yard_lens2/thumbnail" {
		t.Errorf("lens 2 discovery = %+v", disc)
	}

	var pic bytes.Buffer
	if err := jpeg.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 32, 64)), nil); err != nil {
		t.Fatal(err)
	}
	c.PublishThumbnail("yard", pic.Bytes())
	for topic, height := range map[string]int{"wyze/yard/thumbnail": 64, "wyze/yard_lens1/thumbnail": 32, "wyze/yard_lens2/thumbnail": 32} {
		conf, err := jpeg.DecodeConfig(bytes.NewReader([]byte(sent[topic])))
		if err != nil || conf.Height != height {
			t.Errorf("%s: height %d, want %d (%v)", topic, conf.Height, height, err)
		}
	}

	c.PublishCameraInfo(cam)
	var info map[string]any
	if err := json.Unmarshal([]byte(sent["wyze/yard/stream_info"]), &info); err != nil {
		t.Fatal(err)
	}
	if u, _ := info["rtsp_lens1_url"].(string); u == "" {
		t.Errorf("stream_info = %v", info)
	}

	cfg.SplitLenses = false
	c.PublishDiscovery(cam)
	if p := sent["ha/camera/AABBCCDDEEFF_lens2/config"]; p != "" {
		t.Errorf("lens 2 stays in Home Assistant: %s", p)
	}
}
