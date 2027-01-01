package camera

import (
	"strings"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestStreamLinger(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.GwellPort = 5081
	mgr.cfg.Substream = true
	for model, want := range map[string]string{
		"WYZE_CAKP2JFUS": "#linger=5" + stallParam,
		"WVOD1":          "#linger=5", // a battery camera can stop its video
		"AN_RDB1":        "#format=wyze#linger=5",
		"GW_BE1":         "/stream/AABBCCDDEEFF",
		"GW_GC1":         "/stream/AABBCCDDEEFF", // gwell-proxy lingers
	} {
		cam := NewCamera(wyzeapi.CameraInfo{
			Name: "cam", Model: model, MAC: "AABBCCDDEEFF", LanIP: "10.0.0.2", P2PID: "uid", ENR: "enr",
		}, "hd", true, false)
		mgr.cfg.StreamLinger = 5 * time.Second
		if src, _ := mgr.streamSourceFor(cam); !strings.HasSuffix(src, want) {
			t.Errorf("%s: source %q, want suffix %q", model, src, want)
		}
		if sub := mgr.substreamSource(cam); strings.Contains(sub, "linger") {
			t.Errorf("%s: substream %q lingers", model, sub)
		}
		if sub := mgr.substreamSource(cam); strings.Contains(sub, "stall") {
			t.Errorf("%s: substream %q has a stall time", model, sub)
		}
		mgr.cfg.StreamLinger = 0
		if src, _ := mgr.streamSourceFor(cam); strings.Contains(src, "linger") {
			t.Errorf("%s: source %q with the linger off", model, src)
		}
	}
}
