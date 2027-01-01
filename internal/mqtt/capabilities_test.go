package mqtt

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
)

// Each control in the capabilities works: its command topic takes each of its
// values, and the state topic shows one of them.
func TestCapabilities(t *testing.T) {
	c := fullClient(t)
	got := map[string]string{}
	c.publishHook = func(topic, payload string, _ bool) { got[topic] = payload }
	c.PublishAllDiscovery()
	read := func(name string) map[string]capability {
		var msg capabilities
		if err := json.Unmarshal([]byte(got["wyze/"+name+"/capabilities"]), &msg); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out := map[string]capability{}
		for _, one := range msg.Controls {
			if _, ok := out[one.Property]; ok {
				t.Errorf("%s has %s two times", name, one.Property)
			}
			out[one.Property] = one
			if one.Type == "" || one.Label == "" || !strings.HasPrefix(one.CommandTopic, "wyze/"+name+"/") || (one.StateTopic == "") != (one.Type == "command") {
				t.Errorf("%s: %+v", name, one)
			}
			property, ok := strings.CutPrefix(one.CommandTopic, "wyze/"+name+"/set/")
			if !ok || !camcmd.Known(property) {
				continue
			}
			for _, v := range one.Values {
				if _, ok := camcmd.Parse(property, v); !ok {
					t.Errorf("%s: set/%s refuses %q", name, property, v)
				}
			}
		}
		return out
	}
	for _, cam := range allCameras() {
		read(cam.Name())
	}
	v4 := read("v4")
	if s := v4["siren"]; s.CommandTopic != "wyze/v4/set/alarm" || s.StateTopic != "wyze/v4/alarm" {
		t.Errorf("siren: %+v", s)
	}
	if s := v4["motion_sensitivity"]; s.Type != "number" || *s.Min != 1 || *s.Max != 100 || s.Unit != "%" {
		t.Errorf("motion_sensitivity: %+v", s)
	}
	if s := read("bulb")["bulb_color"]; s.Type != "color" {
		t.Errorf("bulb_color: %+v", s)
	}
	if s := read("bell")["quick_reply"]; !slices.Equal(s.Values, []string{"help", "coming", "package"}) || s.Type != "command" {
		t.Errorf("quick_reply: %+v", s)
	}
	if _, ok := read("og")["hor_flip"]; ok {
		t.Error("an OG has no flip command")
	}
	c.sirenEnabled, c.garageDoor = false, false
	c.PublishAllDiscovery()
	if _, ok := read("v4")["siren"]; ok {
		t.Error("the siren is not allowed")
	}
	if _, ok := read("v3")["garage_door"]; ok {
		t.Error("the garage door is not allowed")
	}
}
