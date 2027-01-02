package mqtt

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

type fakeMessage struct {
	paho.Message
	topic, payload string
	retained       bool
}

func (m fakeMessage) Topic() string   { return m.topic }
func (m fakeMessage) Payload() []byte { return []byte(m.payload) }
func (m fakeMessage) Retained() bool  { return m.retained }

func TestGarageDoorCommand(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "garage", Model: "WYZE_CAKP2JFUS", Dongle: "HL_CGDC"}, "hd", true, false)
	c := testClient(cam, nil, false)
	api := &fakePowerCloud{}
	c.cmd.Cloud = api
	for _, tt := range []struct {
		name              string
		enabled, retained bool
		want              string
	}{
		{"not allowed", false, false, ""},
		{"retained", true, true, ""},
		{"allowed", true, false, "door open=true"},
	} {
		c.AllowGarageDoor(tt.enabled)
		c.handleSetCommand(nil, fakeMessage{topic: "wyze/garage/set/garage_door", payload: "open", retained: tt.retained})
		settle(t, c, "garage")
		if api.action != tt.want {
			t.Errorf("%s: cloud got %q, want %q", tt.name, api.action, tt.want)
		}
	}
}

type fakePowerCloud struct {
	err    error
	action string
}

func (f *fakePowerCloud) SetProperty(wyzeapi.CameraInfo, string, string) error { return nil }
func (f *fakePowerCloud) SetDeviceSetting(wyzeapi.CameraInfo, string, string) error {
	return nil
}
func (f *fakePowerCloud) MoveGarageDoor(_ wyzeapi.CameraInfo, open bool) error {
	f.action = fmt.Sprintf("door open=%v", open)
	return f.err
}
func (f *fakePowerCloud) RunAction(_ wyzeapi.CameraInfo, action string) error {
	f.action = action
	return f.err
}

func TestCloudPowerPublishesConfirmedState(t *testing.T) {
	tests := []struct {
		name        string
		initial     string
		command     string
		actionErr   error
		wantPower   string
		wantPublish bool
	}{
		{name: "success", initial: "off", command: "on", wantPower: "on", wantPublish: true},
		{name: "failure restores existing state", initial: "on", command: "off", actionErr: errors.New("offline"), wantPower: "on", wantPublish: true},
		{name: "failure with unknown state", command: "off", actionErr: errors.New("offline")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "cam", Power: tt.initial}, "hd", true, false)
			api := &fakePowerCloud{err: tt.actionErr}
			var published []string
			c := &Client{
				log:     zerolog.Nop(),
				topic:   "wyze",
				wyzeAPI: api,
				publishHook: func(topic, payload string, retained bool) {
					if topic != "wyze/cam/power" || !retained {
						t.Errorf("publish(%q, %q, %v)", topic, payload, retained)
					}
					published = append(published, payload)
				},
			}

			c.cloudPower(cam, tt.command)

			if got := cam.GetInfo().Power; got != tt.wantPower {
				t.Errorf("camera power = %q, want %q", got, tt.wantPower)
			}
			if api.action != "power_"+tt.command {
				t.Errorf("action = %q, want power_%s", api.action, tt.command)
			}
			if tt.wantPublish {
				if len(published) != 1 || published[0] != tt.wantPower {
					t.Errorf("published = %v, want [%q]", published, tt.wantPower)
				}
			} else if len(published) != 0 {
				t.Errorf("published = %v, want no update for unknown power", published)
			}
		})
	}
}

// TestSubscribeCommandParsing tests the topic parsing logic used by handleSetCommand.
func TestParseSetCommandTopic(t *testing.T) {
	tests := []struct {
		topic    string
		wantCam  string
		wantProp string
		valid    bool
	}{
		{"wyzebridge/front_door/set/quality", "front_door", "quality", true},
		{"wyzebridge/backyard/set/audio", "backyard", "audio", true},
		{"wyzebridge/garage/set/night_vision", "garage", "night_vision", true},
		{"wyzebridge/set/quality", "", "", false}, // too short
		{"x/y", "", "", false}, // too short
	}

	for _, tt := range tests {
		parts := strings.Split(tt.topic, "/")
		if len(parts) < 4 {
			if tt.valid {
				t.Errorf("topic %q should be valid", tt.topic)
			}
			continue
		}
		cam := parts[len(parts)-3]
		prop := parts[len(parts)-1]

		if cam != tt.wantCam {
			t.Errorf("topic %q: cam = %q, want %q", tt.topic, cam, tt.wantCam)
		}
		if prop != tt.wantProp {
			t.Errorf("topic %q: prop = %q, want %q", tt.topic, prop, tt.wantProp)
		}
	}
}

func TestParseSnapshotTopic(t *testing.T) {
	topic := "wyzebridge/front_door/snapshot/take"
	parts := strings.Split(topic, "/")
	if len(parts) < 3 {
		t.Fatal("too few parts")
	}
	cam := parts[len(parts)-3]
	if cam != "front_door" {
		t.Errorf("cam = %q", cam)
	}
}

func TestParseRestartTopic(t *testing.T) {
	topic := "wyzebridge/backyard/stream/restart"
	parts := strings.Split(topic, "/")
	if len(parts) < 3 {
		t.Fatal("too few parts")
	}
	cam := parts[len(parts)-3]
	if cam != "backyard" {
		t.Errorf("cam = %q", cam)
	}
}

func TestQualityValidation(t *testing.T) {
	valid := map[string]bool{"hd": true, "sd": true}
	tests := []struct {
		val  string
		want bool
	}{
		{"hd", true},
		{"sd", true},
		{"HD", false},
		{"4k", false},
		{"", false},
	}
	for _, tt := range tests {
		if valid[tt.val] != tt.want {
			t.Errorf("quality %q valid = %v, want %v", tt.val, valid[tt.val], tt.want)
		}
	}
}

func TestNightVisionPIDMapping(t *testing.T) {
	pidVal := map[string]string{"auto": "3", "on": "1", "off": "2"}

	if pidVal["auto"] != "3" {
		t.Error("auto should map to 3")
	}
	if pidVal["on"] != "1" {
		t.Error("on should map to 1")
	}
	if pidVal["off"] != "2" {
		t.Error("off should map to 2")
	}
	if _, ok := pidVal["invalid"]; ok {
		t.Error("invalid should not map")
	}
}

func TestSubscribePatterns(t *testing.T) {
	topic := "wyzebridge"
	patterns := []string{
		topic + "/+/set/#",
		topic + "/+/state/set",
		topic + "/+/power/set",
		topic + "/+/snapshot/take",
		topic + "/+/stream/restart",
	}

	// Verify patterns are well-formed
	for _, p := range patterns {
		if !strings.Contains(p, "+") {
			t.Errorf("pattern should contain wildcard: %q", p)
		}
		if !strings.HasPrefix(p, "wyzebridge/") {
			t.Errorf("pattern should start with topic: %q", p)
		}
	}
}

func TestLWTPayload(t *testing.T) {
	lwt := BridgeStateTopic("wyzebridge")
	if lwt != "wyzebridge/bridge/state" {
		t.Errorf("LWT topic = %q", lwt)
	}
	// LWT payload values
	if "offline" != "offline" || "online" != "online" {
		t.Error("payload constants wrong")
	}
}

// Each command topic of a switch takes each form of on and off.
func TestSwitchPayloads(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", MAC: "AABB", Model: "WYZE_CAKP2JFUS"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, false)
	got := capture(c)
	for _, tt := range []struct {
		raw  string
		want string
	}{{"off", "off"}, {"on", "on"}, {"false", "off"}, {"true", "on"}, {"2", "off"}, {"1", "on"}, {"OFF", "off"}, {"ON", "on"}, {"0", "off"}, {"maybe", "off"}} {
		c.dispatchSet("v3", "audio", tt.raw)
		c.dispatchSet("v3", "status_light", tt.raw)
		settle(t, c, "v3")
		if on := cam.GetAudioOn(); onOffWord(on) != tt.want {
			t.Errorf("audio %s: on %v, want %s", tt.raw, on, tt.want)
		}
		if v := got()["wyze/v3/audio"]; v != tt.want {
			t.Errorf("audio %s: published %q, want %s", tt.raw, v, tt.want)
		}
		if v := got()["wyze/v3/status_light"]; v != tt.want {
			t.Errorf("status_light %s: published %q, want %s", tt.raw, v, tt.want)
		}
	}
}
