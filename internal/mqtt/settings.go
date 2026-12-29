package mqtt

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// paths says which ways to cam the settings have.
func (c *Client) paths(cam *camera.Camera, info wyzeapi.CameraInfo) camcmd.Paths {
	return camcmd.Paths{
		Info:  info,
		TUTK:  cam.UsesTUTK() || c.camMgr.HasLightStream(cam),
		Cloud: true,
		Gwell: c.gwell != nil,
	}
}

// component is the Home Assistant component of a control that has an icon.
func component(ctl camcmd.Control) string {
	switch {
	case ctl.Switch():
		return "switch"
	case ctl.Max > 0:
		return "number"
	}
	return "select"
}

// publishSettings registers the controls that need no entity of their own
// kind, and the bulb. live is for a camera whose settings need its stream.
// The entity of a setting that the camera does not have is removed.
func (c *Client) publishSettings(name, mac string, paths camcmd.Paths, live bool, device map[string]any) {
	for _, ctl := range camcmd.Controls {
		if ctl.Icon == "" {
			continue
		}
		if ctl.Press {
			c.publishButtons(name, mac, ctl, paths, live, device)
			continue
		}
		kind := component(ctl)
		topic := fmt.Sprintf("%s/%s/%s_%s/config", c.dtopic, kind, mac, ctl.Property)
		if !paths.Has(ctl.Property) {
			if !paths.Info.IsTutkStreamer() {
				c.publish(topic, "", true)
			}
			continue
		}
		cfg := c.whenAvailable(name, live, map[string]any{
			"name":            paths.Info.Nickname + " " + ctl.Label,
			"unique_id":       "wyze_" + mac + "_" + ctl.Property,
			"state_topic":     fmt.Sprintf("%s/%s/%s", c.topic, name, ctl.Property),
			"command_topic":   fmt.Sprintf("%s/%s/set/%s", c.topic, name, ctl.Property),
			"icon":            ctl.Icon,
			"entity_category": "config",
			"device":          device,
		})
		switch kind {
		case "switch":
			cfg["payload_on"], cfg["payload_off"] = "on", "off"
		case "number":
			cfg["min"], cfg["max"], cfg["step"], cfg["mode"] = ctl.Min, ctl.Max, max(1, ctl.Step), "slider"
			if ctl.Unit != "" {
				cfg["unit_of_measurement"] = ctl.Unit
			}
		default:
			var options []string
			for _, o := range ctl.Options {
				options = append(options, o.Value)
			}
			cfg["options"] = options
		}
		c.publishDiscoveryConfig(topic, cfg)
	}
	if paths.Has("bulb") {
		c.publishBulb(name, mac, paths.Info.Nickname, live, device)
	}
}

func (c *Client) buttonTopic(mac string, ctl camcmd.Control, o camcmd.Option) string {
	return fmt.Sprintf("%s/button/%s_%s_%s/config", c.dtopic, mac, ctl.Property, o.Value)
}

// publishButtons registers one button for each option of a control with no
// state, and removes those that the camera does not have.
func (c *Client) publishButtons(name, mac string, ctl camcmd.Control, paths camcmd.Paths, live bool, device map[string]any) {
	var has []camcmd.Option
	if paths.Has(ctl.Property) {
		has = paths.Options(ctl)
	}
	for _, o := range ctl.Options {
		topic := c.buttonTopic(mac, ctl, o)
		if !slices.Contains(has, o) {
			if !paths.Info.IsTutkStreamer() {
				c.publish(topic, "", true)
			}
			continue
		}
		c.publishDiscoveryConfig(topic, c.whenAvailable(name, live, map[string]any{
			"name":          fmt.Sprintf("%s %s: %s", paths.Info.Nickname, ctl.Label, o.Label),
			"unique_id":     fmt.Sprintf("wyze_%s_%s_%s", mac, ctl.Property, o.Value),
			"command_topic": fmt.Sprintf("%s/%s/set/%s", c.topic, name, ctl.Property),
			"payload_press": o.Value,
			"icon":          ctl.Icon,
			"device":        device,
		}))
	}
}

// publishBulb registers the lamp of a Bulb Cam as one light with
// brightness, color and white temperature.
func (c *Client) publishBulb(name, mac, nickname string, live bool, device map[string]any) {
	state := func(p string) string { return fmt.Sprintf("%s/%s/%s", c.topic, name, p) }
	set := func(p string) string { return fmt.Sprintf("%s/%s/set/%s", c.topic, name, p) }
	c.publishDiscoveryConfig(fmt.Sprintf("%s/light/%s_bulb/config", c.dtopic, mac), c.whenAvailable(name, live, map[string]any{
		"name":                     nickname + " Bulb",
		"unique_id":                "wyze_" + mac + "_bulb",
		"state_topic":              state("bulb"),
		"command_topic":            set("bulb"),
		"payload_on":               "on",
		"payload_off":              "off",
		"brightness_state_topic":   state("bulb_brightness"),
		"brightness_command_topic": set("bulb_brightness"),
		"brightness_scale":         100,
		"color_temp_kelvin":        true,
		"min_kelvin":               2700,
		"max_kelvin":               6500,
		"color_temp_state_topic":   state("bulb_temperature"),
		"color_temp_command_topic": set("bulb_temperature"),
		"rgb_state_topic":          state("bulb_color"),
		"rgb_command_topic":        set("bulb_color"),
		"rgb_command_template":     "{{ '#%02x%02x%02x' | format(red, green, blue) }}",
		"rgb_value_template":       "{{ value[1:3] | int(base=16) }},{{ value[3:5] | int(base=16) }},{{ value[5:7] | int(base=16) }}",
		"device":                   device,
	}))
}

// catalogSetting says whether property is a setting of the control catalog.
func catalogSetting(property string) bool {
	return slices.ContainsFunc(camcmd.Controls, func(ctl camcmd.Control) bool { return ctl.Property == property })
}

// readLight publishes the light of a camera that reports it.
func (c *Client) readLight(ctx context.Context, r paramReader, camName string) {
	info, err := r.GetLight(ctx, camName)
	if err != nil {
		if !errors.Is(err, wyzectl.ErrNoLight) {
			c.log.Debug().Err(err).Str("cam", camName).Msg("light state read failed")
		}
		return
	}
	model := ""
	if cam := c.camMgr.GetCamera(camName); cam != nil {
		model = cam.GetInfo().Model
	}
	c.publishValues(camName, camcmd.LightValues(model, info))
}

func (c *Client) publishValues(camName string, values map[string]string) {
	for topic, v := range values {
		c.publish(fmt.Sprintf("%s/%s/%s", c.topic, camName, topic), v, true)
	}
}
