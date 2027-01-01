package mqtt

import (
	"encoding/json"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
)

// capabilities is the payload of <topic>/<cam>/capabilities: what the camera
// has, for a program that does not use the Home Assistant discovery.
type capabilities struct {
	Model    string       `json:"model"`
	Controls []capability `json:"controls"`
}

// capability is one control of a camera. Type says which fields it has: a
// switch and a select have Values, a number has Min and Max, a color is
// #rrggbb, and a command has Values but no StateTopic.
type capability struct {
	Property string   `json:"property"`
	Label    string   `json:"label"`
	Type     string   `json:"type"`
	Values   []string `json:"values,omitempty"`
	Min      *int     `json:"min,omitempty"`
	Max      *int     `json:"max,omitempty"`
	Step     int      `json:"step,omitempty"`
	Unit     string   `json:"unit,omitempty"`
	// StateTopic is retained. CommandTopic takes one of Values.
	StateTopic   string `json:"state_topic,omitempty"`
	CommandTopic string `json:"command_topic"`
}

func (c *Client) publishCapabilities(cam *camera.Camera, paths camcmd.Paths) {
	data, _ := json.Marshal(c.capabilities(cam, paths))
	c.publish(c.topic+"/"+cam.Name()+"/capabilities", string(data), true)
}

func (c *Client) capabilities(cam *camera.Camera, paths camcmd.Paths) capabilities {
	info := cam.GetInfo()
	base := c.topic + "/" + cam.Name() + "/"
	out := capabilities{Model: info.Model}
	add := func(kind, property, label, state, command string, values ...string) {
		if state != "" {
			state = base + state
		}
		out.Controls = append(out.Controls, capability{
			Property: property, Label: label, Type: kind, Values: values, StateTopic: state, CommandTopic: base + command,
		})
	}
	add("command", "state", "Stream", "", "state/set", "start", "stop")
	add("switch", "power", "Power", "power", "power/set", "on", "off")
	add("switch", "recording", "Recording", "recording", "record/set", "on", "off")
	add("select", "quality", "Quality", "quality", "set/quality", "hd", "sd")
	add("switch", "audio", "Audio", "audio", "set/audio", "on", "off")
	add("command", "reconnect", "Reconnect", "", "stream/restart")
	add("command", "snapshot", "Snapshot", "", "snapshot/take")

	reported := c.reported(cam.Name(), paths)
	for _, ctl := range camcmd.Controls {
		switch {
		case !paths.Has(ctl.Property), ctl.Reported && !reported[ctl.Property],
			ctl.Property == "siren" && !c.sirenEnabled, ctl.Property == "garage_door" && !c.garageDoor:
			continue
		}
		one := capability{Property: ctl.Property, Label: ctl.Label, Unit: ctl.Unit, Step: ctl.Step}
		switch {
		case ctl.Color:
			one.Type = "color"
		case ctl.Max > 0:
			one.Type, one.Min, one.Max = "number", &ctl.Min, &ctl.Max
		default:
			one.Type, one.Values = component(ctl), optionValues(paths.Options(ctl))
		}
		topic := ctl.Property
		if topic == "siren" {
			topic = "alarm"
		}
		one.CommandTopic = base + "set/" + topic
		if ctl.Press {
			one.Type = "command"
		} else {
			one.StateTopic = base + topic
		}
		out.Controls = append(out.Controls, one)
	}

	tutk := info.IsTutkStreamer() || cam.UsesTUTK()
	if tutk {
		add("command", "take_photo", "Take photo", "", "set/take_photo")
	}
	if m, _ := c.liveMover(cam, info); info.IsPanCam() && (tutk || m != nil) {
		add("command", "rotary_step", "Turn one step", "", "set/rotary_step", "left", "right", "up", "down")
		add("command", "reset_rotation", "Go home", "", "set/reset_rotation")
		add("select", "cruise_point", "Cruise point", "cruise_point", "set/cruise_point", "1", "2", "3", "4")
	}
	return out
}
