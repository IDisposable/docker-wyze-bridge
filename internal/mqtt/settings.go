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

// addControls registers the settings of the catalog that need no entity of
// their own kind, and the bulb. It removes those that the camera does not have.
func (d *haDevice) addControls(paths camcmd.Paths, live bool) {
	for _, ctl := range camcmd.Controls {
		if ctl.Icon == "" {
			continue
		}
		if ctl.Press {
			d.addButtons(ctl, paths, live)
			continue
		}
		kind := component(ctl)
		if !paths.Has(ctl.Property) {
			d.remove(kind, ctl.Property)
			continue
		}
		cfg := map[string]any{
			"state_topic":     d.topic(ctl.Property),
			"command_topic":   d.set(ctl.Property),
			"icon":            ctl.Icon,
			"entity_category": categoryConfig,
		}
		switch kind {
		case "switch":
			cfg["payload_on"], cfg["payload_off"] = "on", "off"
		case "number":
			cfg["min"], cfg["max"], cfg["step"], cfg["mode"] = ctl.Min, ctl.Max, max(1, ctl.Step), "slider"
			if ctl.Unit != "" {
				cfg["unit_of_measurement"] = ctl.Unit
			}
		default:
			cfg["options"] = optionValues(ctl.Options)
		}
		d.addWhen(live, kind, ctl.Property, ctl.Label, cfg)
	}
	if paths.Has("bulb") {
		d.addBulb(live)
	}
}

func optionValues(options []camcmd.Option) []string {
	var out []string
	for _, o := range options {
		out = append(out, o.Value)
	}
	return out
}

// addButtons registers one button for each option of a control with no state,
// and removes those that the camera does not have.
func (d *haDevice) addButtons(ctl camcmd.Control, paths camcmd.Paths, live bool) {
	var has []camcmd.Option
	if paths.Has(ctl.Property) {
		has = paths.Options(ctl)
	}
	for _, o := range ctl.Options {
		suffix := ctl.Property + "_" + o.Value
		if !slices.Contains(has, o) {
			d.remove("button", suffix)
			continue
		}
		d.addWhen(live, "button", suffix, ctl.Label+": "+o.Label, map[string]any{
			"command_topic": d.set(ctl.Property),
			"payload_press": o.Value,
			"icon":          ctl.Icon,
		})
	}
}

// addBulb registers the lamp of a Bulb Cam as one light with brightness, color
// and white temperature.
func (d *haDevice) addBulb(live bool) {
	d.addWhen(live, "light", "bulb", "Bulb", d.onOff("bulb", map[string]any{
		"brightness_state_topic":   d.topic("bulb_brightness"),
		"brightness_command_topic": d.set("bulb_brightness"),
		"brightness_scale":         100,
		"color_temp_kelvin":        true,
		"min_kelvin":               2700,
		"max_kelvin":               6500,
		"color_temp_state_topic":   d.topic("bulb_temperature"),
		"color_temp_command_topic": d.set("bulb_temperature"),
		"rgb_state_topic":          d.topic("bulb_color"),
		"rgb_command_topic":        d.set("bulb_color"),
		"rgb_command_template":     "{{ '#%02x%02x%02x' | format(red, green, blue) }}",
		"rgb_value_template":       "{{ value[1:3] | int(base=16) }},{{ value[3:5] | int(base=16) }},{{ value[5:7] | int(base=16) }}",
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
