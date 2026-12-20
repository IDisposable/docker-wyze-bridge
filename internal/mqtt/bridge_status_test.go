package mqtt

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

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
	if string(data) != `{"healthy":false,"restarts":0,"panics":{"count":0}}` {
		t.Errorf("zero status: %s", data)
	}
}

func TestBridgeStatusDiscovery(t *testing.T) {
	c := &Client{topic: "wyzebridge", dtopic: "homeassistant"}
	c.AddSidecar("go2rtc", "go2rtc", &proc.Tracker{}, func() error { return nil }, false)
	c.AddSidecar("gwell_proxy", "gwell-proxy", &proc.Tracker{}, nil, true)
	device := map[string]any{"identifiers": []string{"wyze_bridge"}}

	cfgs := c.bridgeStatusDiscovery(device)
	if len(cfgs) != 8 {
		t.Fatalf("got %d configs, want 8: %v", len(cfgs), cfgs)
	}
	if p := cfgs["homeassistant/sensor/wyze_bridge_panics/config"]; p["state_topic"] != "wyzebridge/bridge/panics" || p["value_template"] != "{{ value_json.count }}" {
		t.Errorf("bridge panics: %v", p)
	}
	if p := cfgs["homeassistant/sensor/wyze_bridge_gwell_proxy_panics/config"]; p["state_topic"] != "wyzebridge/bridge/gwell_proxy" || p["value_template"] != "{{ value_json.panics.count }}" {
		t.Errorf("gwell-proxy panics: %v", p)
	}
	if _, ok := cfgs["homeassistant/sensor/wyze_bridge_go2rtc_panics/config"]; ok {
		t.Error("panic counter for a sidecar that reports none")
	}
	btn := cfgs["homeassistant/button/wyze_bridge_go2rtc_restart/config"]
	if btn["command_topic"] != "wyzebridge/bridge/go2rtc/restart" || btn["device_class"] != "restart" {
		t.Errorf("go2rtc restart button: %v", btn)
	}
	if _, ok := cfgs["homeassistant/button/wyze_bridge_gwell_proxy_restart/config"]; ok {
		t.Error("restart button for a sidecar with no restart func")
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
		if _, button := cfg["command_topic"]; !button && cfg["entity_category"] != "diagnostic" {
			t.Errorf("%s: not diagnostic", topic)
		}
		if _, ok := cfg["device"]; !ok {
			t.Errorf("%s: no device", topic)
		}
	}
}

func TestRestartSidecar(t *testing.T) {
	c := &Client{}
	ran := make(chan struct{}, 1)
	c.restartSidecar(sidecar{name: "go2rtc", restart: func() error {
		ran <- struct{}{}
		return errors.New("not running")
	}})
	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatal("restart func did not run")
	}
}
