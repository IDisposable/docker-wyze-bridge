package mqtt

import (
	"context"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
	"github.com/rs/zerolog"
)

// cardCloud gives one card state, as a V3 and a V4 do.
type cardCloud struct {
	fakeCloudReader
	card string
}

func (f *cardCloud) GetHardwareState(wyzeapi.CameraInfo) (*wyzeapi.HardwareState, error) {
	return &wyzeapi.HardwareState{Card: f.card}, nil
}

func TestTUTKCard(t *testing.T) {
	c, got := recordingClient()
	c.camMgr = camera.NewManager(&config.Config{}, nil, nil, zerolog.Nop())
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", MAC: "CCDD", Model: "WYZE_CAKP2JFUS"}, "hd", true, false)
	c.camMgr.InjectCamera("v3", cam)
	state, used := "homeassistant/sensor/CCDD_sd_card/config", "homeassistant/sensor/CCDD_sd_card_used/config"

	c.PublishDiscovery(cam)
	if got[state] != "" || got[used] != "" {
		t.Fatal("card sensors before a report")
	}

	if err := c.pollHardware(&cardCloud{card: "ready"}, cam); err != nil {
		t.Fatal(err)
	}
	if got["wyze/v3/sd_card"] != "ready" || got[state] == "" {
		t.Errorf("after the cloud read: state %q, sensor %q", got["wyze/v3/sd_card"], got[state])
	}
	if got[used] != "" || got["wyze/v3/sd_card_used"] != "" {
		t.Error("used space before the camera reported it")
	}

	r := &fakeReader{card: &wyzectl.Card{Status: 1, Capacity: 121866, Free: 4131}}
	c.readCard(context.Background(), r, "v3")
	if got["wyze/v3/sd_card_used"] != "96" || got["wyze/v3/sd_card_total"] != "121866" || got[used] == "" {
		t.Errorf("after the login: used %q, total %q, sensor %q", got["wyze/v3/sd_card_used"], got["wyze/v3/sd_card_total"], got[used])
	}

	// The card was taken out after the login.
	if err := c.pollHardware(&cardCloud{card: "none"}, cam); err != nil {
		t.Fatal(err)
	}
	c.readCard(context.Background(), r, "v3")
	if got["wyze/v3/sd_card"] != "none" {
		t.Errorf("state = %q, want none: the cloud is newer than the login", got["wyze/v3/sd_card"])
	}
}
