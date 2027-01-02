package mqtt

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

func recordingClient() (*Client, map[string]string) {
	published := map[string]string{}
	return &Client{
		topic:  "wyze",
		dtopic: "homeassistant",
		log:    zerolog.Nop(),
		publishHook: byEntity("homeassistant", func(topic, payload string, _ bool) {
			published[topic] = payload
		}),
	}, published
}

func TestPublishCloudProps(t *testing.T) {
	props := map[string]string{"P1": "0", "P1047": "1", "P1029": "0", "P1049": "2", "P1056": "1", "P1063": "2", "P8": "90"}
	tests := []struct {
		name string
		info wyzeapi.CameraInfo
		want map[string]string
	}{
		{"TUTK keeps local motion", wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS"}, map[string]string{
			"wyze/v3/notifications": "off", "wyze/v3/alarm": "off", "wyze/v3/spotlight": "on",
		}},
		{"WebRTC takes cloud motion", wyzeapi.CameraInfo{Name: "door", Model: "AN_RDB1"}, map[string]string{
			"wyze/door/notifications": "off", "wyze/door/motion_detection": "on", "wyze/door/alarm": "off", "wyze/door/spotlight": "on",
		}},
		{"Outdoor Cam motion is P1029", wyzeapi.CameraInfo{Name: "yard", Model: "WVOD1"}, map[string]string{
			"wyze/yard/notifications": "off", "wyze/yard/alarm": "off", "wyze/yard/spotlight": "on",
		}},
		{"V4 light is P1063", wyzeapi.CameraInfo{Name: "v4", Model: "HL_CAM4"}, map[string]string{
			"wyze/v4/notifications": "off", "wyze/v4/alarm": "off", "wyze/v4/spotlight": "off",
		}},
		{"V4 settings", wyzeapi.CameraInfo{Name: "gate", Model: "HL_CAM4"}, map[string]string{
			"wyze/gate/notifications": "off", "wyze/gate/alarm": "off", "wyze/gate/spotlight": "off",
			"wyze/gate/motion_light": "on", "wyze/gate/motion_light_time": "15", "wyze/gate/warning_interval": "30",
		}},
		{"V4 light accessory is P1056", wyzeapi.CameraInfo{Name: "v4", Model: "HL_CAM4", Dongle: "HL_CAM3SS"}, map[string]string{
			"wyze/v4/notifications": "off", "wyze/v4/alarm": "off", "wyze/v4/spotlight": "on",
		}},
		{"garage dongle has no spotlight", wyzeapi.CameraInfo{Name: "garage", Model: "WYZE_CAKP2JFUS", Dongle: "HL_CGDC"}, map[string]string{
			"wyze/garage/notifications": "off", "wyze/garage/alarm": "off", "wyze/garage/garage_door": "open",
		}},
	}
	for _, tt := range tests {
		c, got := recordingClient()
		cam := camera.NewCamera(tt.info, "hd", true, false)
		if tt.info.Model == "WVOD1" {
			cam.SetForceWebRTC(true)
			tt.want["wyze/yard/motion_detection"] = "off"
		}
		read := maps.Clone(props)
		if tt.name == "V4 settings" {
			maps.Copy(read, map[string]string{"P1069": "1", "P1070": "15", "P1077": "1"})
		}
		c.publishCloudProps(cam, read)
		if !maps.Equal(got, tt.want) {
			t.Errorf("%s: published %v\nwant %v", tt.name, got, tt.want)
		}
	}
}

func TestGarageDoorState(t *testing.T) {
	c, got := recordingClient()
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "garage", MAC: "CCDD", Model: "WYZE_CAKP2JFUS", Dongle: "HL_CGDC"}, "hd", true, false)
	for value, want := range map[string]string{"0": "closed", "2": "closed", "1": "open", "": ""} {
		clear(got)
		c.publishCloudProps(cam, map[string]string{"P1056": value})
		if got["wyze/garage/garage_door"] != want {
			t.Errorf("P1056 %q: %q, want %q", value, got["wyze/garage/garage_door"], want)
		}
	}
	clear(got)
	c.noteCloudSet("garage")
	c.publishCloudProps(cam, map[string]string{"P1056": "1"})
	if v, ok := got["wyze/garage/garage_door"]; ok {
		t.Errorf("published %q while the door moves", v)
	}

	cover, sensor := "homeassistant/cover/CCDD_garage_door/config", "homeassistant/binary_sensor/CCDD_garage_door/config"
	for _, on := range []bool{false, true} {
		c.AllowGarageDoor(on)
		c.PublishDiscovery(cam)
		if (got[cover] != "") != on || (got[sensor] != "") == on {
			t.Errorf("allowed %v: cover %q, sensor %q", on, got[cover], got[sensor])
		}
	}
	if !strings.Contains(got[cover], `"payload_stop":null`) {
		t.Errorf("the cover has a stop: %s", got[cover])
	}
}

func TestCloudDiscovery(t *testing.T) {
	rssi, sig := -58, 3
	c, got := recordingClient()
	c.PublishDiscovery(camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", MAC: "AABB", Model: "WYZE_CAKP2JFUS", RSSI: &rssi, SignalStrength: &sig}, "hd", true, false))
	for _, topic := range []string{
		"homeassistant/switch/AABB_notifications/config",
		"homeassistant/sensor/AABB_wifi/config",
		"homeassistant/sensor/AABB_rssi/config",
	} {
		if got[topic] == "" {
			t.Errorf("%s not published", topic)
		}
	}

	c, got = recordingClient()
	c.PublishDiscovery(camera.NewCamera(wyzeapi.CameraInfo{Name: "pan", MAC: "CCDD", Model: "HL_PAN4"}, "hd", true, false))
	if got["homeassistant/switch/CCDD_notifications/config"] == "" {
		t.Error("devicemgmt model: no notifications switch")
	}
	if _, ok := got["homeassistant/sensor/CCDD_battery/config"]; ok {
		t.Error("battery sensor on a wired camera")
	}
	if _, ok := got["homeassistant/sensor/CCDD_wifi/config"]; ok {
		t.Error("wifi sensor with no device list value")
	}
}

func TestPublishDeviceState(t *testing.T) {
	on, off, level := true, false, 87
	c, got := recordingClient()
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "sun", Model: "ME_WCO3"}, "hd", true, false)
	c.publishDeviceState(cam, &wyzeapi.DeviceState{Power: &on, Notifications: &off, Motion: &on, Siren: &off, Battery: &level})
	want := map[string]string{
		"wyze/sun/power": "on", "wyze/sun/notifications": "off", "wyze/sun/motion_detection": "on",
		"wyze/sun/alarm": "off", "wyze/sun/battery": "87",
	}
	if !maps.Equal(got, want) {
		t.Errorf("published %v\nwant %v", got, want)
	}
	if cam.GetInfo().Power != "on" {
		t.Errorf("camera power = %q, want on", cam.GetInfo().Power)
	}
}

func TestDeviceMgmtDiscovery(t *testing.T) {
	spot, siren := "homeassistant/switch/CCDD_spotlight/config", "homeassistant/siren/CCDD_alarm/config"
	for _, tt := range []struct {
		model           string
		sirenEnabled    bool
		spot, siren, bt bool
	}{
		{"ME_WCO3", true, true, true, true},
		{"ME_WCO3", false, true, false, true},
		{"HL_BCP", true, true, true, false},
		{"HL_BCP", false, true, false, false},
	} {
		c, got := recordingClient()
		c.sirenEnabled = tt.sirenEnabled
		c.PublishDiscovery(camera.NewCamera(wyzeapi.CameraInfo{Name: "cam", MAC: "CCDD", Model: tt.model}, "hd", true, false))
		if (got[spot] != "") != tt.spot || (got[siren] != "") != tt.siren || (got["homeassistant/sensor/CCDD_battery/config"] != "") != tt.bt || (got["homeassistant/binary_sensor/CCDD_charging/config"] != "") != tt.bt {
			t.Errorf("%s siren=%v: spotlight %q, siren %q", tt.model, tt.sirenEnabled, got[spot], got[siren])
		}
		if space := got["homeassistant/sensor/CCDD_sd_card_used/config"] != ""; space != tt.bt {
			t.Errorf("%s: used space sensor = %v, want %v", tt.model, space, tt.bt)
		}
		for _, topic := range []string{"button/CCDD_reboot", "switch/CCDD_status_light", "switch/CCDD_motion_tagging", "sensor/CCDD_sd_card"} {
			if got["homeassistant/"+topic+"/config"] == "" {
				t.Errorf("%s: no %s", tt.model, topic)
			}
		}
	}

	c, got := recordingClient()
	c.PublishDiscovery(camera.NewCamera(wyzeapi.CameraInfo{Name: "og", MAC: "CCDD", Model: "GW_GC1"}, "hd", true, false))
	if got["homeassistant/button/CCDD_reboot/config"] == "" {
		t.Error("OG: no reboot")
	}
	if got["homeassistant/switch/CCDD_status_light/config"] != "" {
		t.Error("OG: status light with no gwell-proxy")
	}
	c.gwell = nopGwell{}
	c.PublishDiscovery(camera.NewCamera(wyzeapi.CameraInfo{Name: "og", MAC: "CCDD", Model: "GW_GC1"}, "hd", true, false))
	for _, topic := range []string{"switch/CCDD_status_light", "switch/CCDD_motion_tagging", "select/CCDD_night_trigger"} {
		if got["homeassistant/"+topic+"/config"] == "" {
			t.Errorf("OG with gwell-proxy: no %s", topic)
		}
	}
}

type nopGwell struct{}

func (nopGwell) SetNightVision(context.Context, string, int, wyzectl.NightVisionMode) error {
	return nil
}
func (nopGwell) SetSetting(context.Context, string, int, string, int) error { return nil }
func (nopGwell) QuickReply(context.Context, string, int) error              { return nil }
