package mqtt

import (
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestSpotlightDiscovery(t *testing.T) {
	const topic = "homeassistant/switch/CCDD_spotlight/config"
	for _, tt := range []struct {
		model, dongle string
		want          bool
	}{
		{"HL_PAN3", "", false},
		{"WYZECP1_JEF", "", false},
		{"HL_PAN3", "HL_CFL", true},
		{"WYZE_CAKP2JFUS", "", true},
		{"WYZE_CAKP2JFUS", "HL_CGDC", false},
		{"HL_CAM4", "", true},
		{"HL_NEW", "", true},
		{"GW_GC1", "", true},
	} {
		c, got := recordingClient()
		c.PublishDiscovery(camera.NewCamera(wyzeapi.CameraInfo{Name: "cam", MAC: "CCDD", LanIP: "10.0.0.2", P2PID: "uid", Model: tt.model, Dongle: tt.dongle}, "hd", true, false))
		payload, ok := got[topic]
		if (payload != "") != tt.want || !ok {
			t.Errorf("%s dongle %q: config %q (published %v), want a switch: %v", tt.model, tt.dongle, payload, ok, tt.want)
		}
	}
}
