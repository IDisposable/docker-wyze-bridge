package mqtt

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
)

func TestVersionInfoKeepsLastGo2RTC(t *testing.T) {
	c := &Client{rootCtx: context.Background(), status: bridgeStatus{version: "5.2.0"}}
	fail := false
	c.SetGo2RTCInfo(func(context.Context) (string, string, error) {
		if fail {
			return "", "", errors.New("down")
		}
		return "1.9.14", "abc123", nil
	})

	want := versionInfo{Version: "5.2.0", Go2RTCVersion: "1.9.14", Go2RTCRevision: "abc123"}
	if got := c.versionInfo(); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	fail = true
	if got := c.versionInfo(); got != want {
		t.Errorf("after a failed lookup: got %+v, want %+v", got, want)
	}
}

func TestVersionInfoWithoutGo2RTC(t *testing.T) {
	c := &Client{rootCtx: context.Background(), status: bridgeStatus{version: "dev"}}
	data, _ := json.Marshal(c.versionInfo())
	if string(data) != `{"version":"dev"}` {
		t.Errorf("got %s", data)
	}
}

func TestSidecarPayload(t *testing.T) {
	data, _ := json.Marshal(proc.Status{})
	if string(data) != `{"healthy":false,"restarts":0}` {
		t.Errorf("zero status: %s", data)
	}
}

func TestBridgeStatusDiscovery(t *testing.T) {
	c := &Client{topic: "wyzebridge", dtopic: "homeassistant"}
	c.AddSidecar("go2rtc", "go2rtc", &proc.Tracker{})
	c.AddSidecar("gwell_proxy", "gwell-proxy", &proc.Tracker{})
	device := map[string]interface{}{"identifiers": []string{"wyze_bridge"}}

	cfgs := c.bridgeStatusDiscovery(device)
	if len(cfgs) != 5 {
		t.Fatalf("got %d configs, want 5: %v", len(cfgs), cfgs)
	}
	ver := cfgs["homeassistant/sensor/wyze_bridge_version/config"]
	if ver["state_topic"] != "wyzebridge/bridge/version" {
		t.Errorf("version: %v", ver)
	}
	prob := cfgs["homeassistant/binary_sensor/wyze_bridge_gwell_proxy_problem/config"]
	if prob["state_topic"] != "wyzebridge/bridge/gwell_proxy" || prob["device_class"] != "problem" {
		t.Errorf("gwell problem: %v", prob)
	}
	rs := cfgs["homeassistant/sensor/wyze_bridge_go2rtc_restarts/config"]
	if rs["state_topic"] != "wyzebridge/bridge/go2rtc" || rs["state_class"] != "total_increasing" {
		t.Errorf("go2rtc restarts: %v", rs)
	}
	for topic, cfg := range cfgs {
		if cfg["entity_category"] != "diagnostic" {
			t.Errorf("%s: not diagnostic", topic)
		}
		if _, ok := cfg["device"]; !ok {
			t.Errorf("%s: no device", topic)
		}
	}
}
