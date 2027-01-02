package camcmd

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// Paths says which ways to a camera the bridge has.
type Paths struct {
	Info wyzeapi.CameraInfo
	// TUTK is a session of the camera's own stream or of its light stream.
	TUTK  bool
	Cloud bool
	Gwell bool // gwell-proxy runs
}

// Has says whether Set has a command for property on the camera.
func (p Paths) Has(property string) bool {
	spec, ok := settings[property]
	if !ok {
		return false
	}
	info := p.Info
	switch property {
	case "spotlight":
		return info.HasLight()
	case "siren":
		return p.TUTK || info.HasLakeSiren() || p.Cloud && info.HasCloudSiren()
	case "garage_door":
		return p.Cloud && info.HasGarageDoor()
	case "motion_detection", "notifications":
		if p.Cloud {
			return true
		}
	}
	return p.TUTK && spec.hasLocal(info) ||
		p.Cloud && info.HasCloudSetting(property) ||
		p.Gwell && spec.gwell != nil && info.HasGwellSetting(property)
}

func (s setting) hasLocal(info wyzeapi.CameraInfo) bool {
	return s.local != nil && (s.cams == nil || s.cams(info))
}

// Groups are the tabs of the settings panel, in order.
var Groups = []string{Pan, Picture, Motion, Light, Device}

const (
	Pan     = "Pan / Tilt"
	Picture = "Picture"
	Motion  = "Detection"
	Light   = "Light"
	Device  = "Camera"
)

// Option is one value of a control, shown as a button.
type Option struct {
	Value, Label, Hint string
	Confirm            string // question before the value is sent
}

// Control is how the pages and Home Assistant show a setting. It has
// Options, a number range, or Color.
type Control struct {
	Property, Label, Group string
	Options                []Option
	Min, Max, Step         int
	Unit                   string
	Color                  bool // #rrggbb
	// Icon is for the Home Assistant entity of a setting that needs no
	// special entity; "" is one that the mqtt package builds itself, or that
	// has none.
	Icon string
	// Reported: only a TUTK camera that reports the setting has it.
	Reported bool
	// Press: the camera does something once, so there is no state to show.
	Press bool
}

// Press says whether property is a command with no state.
func Press(property string) bool {
	return slices.ContainsFunc(Controls, func(c Control) bool { return c.Press && c.Property == property })
}

// Options are the values of ctl that the camera has.
func (p Paths) Options(ctl Control) []Option {
	if ctl.Property != "quick_reply" {
		return ctl.Options
	}
	has := p.Info.QuickReplies()
	return slices.DeleteFunc(slices.Clone(ctl.Options), func(o Option) bool { return !slices.Contains(has, o.Value) })
}

// Switch says whether the values are on and off.
func (c Control) Switch() bool {
	return len(c.Options) == 2 && c.Options[0].Value == "on" && c.Options[1].Value == "off"
}

var onOffOptions = []Option{{Value: "on", Label: "On"}, {Value: "off", Label: "Off"}}

// lightTimes are the seconds that each camera with motion_light_time takes.
var lightTimes = []Option{{Value: "15", Label: "15 s"}, {Value: "30", Label: "30 s"}, {Value: "60", Label: "1 min"},
	{Value: "180", Label: "3 min"}, {Value: "300", Label: "5 min"}}

var (
	warningTones     = []Option{{Value: "voice", Label: "Voice"}, {Value: "tone", Label: "Tone"}}
	warningIntervals = []Option{{Value: "10", Label: "10 s"}, {Value: "30", Label: "30 s"}, {Value: "60", Label: "1 min"},
		{Value: "once", Label: "Once"}}

	chimeTypes = []Option{
		{Value: "none", Label: "None"},
		{Value: "digital", Label: "Digital"},
		{Value: "mechanical", Label: "Mechanical"},
	}

	quickReplies = []Option{
		{Value: "help", Label: "Can I help you?"},
		{Value: "coming", Label: "Be there shortly"},
		{Value: "package", Label: "Leave package at door"},
		{Value: "recorded", Label: "You are being recorded"},
		{Value: "tone", Label: "Tone"},
	}
)

// motionLevels is the highest motion_level. The camera counts from 0, the
// highest, down to the lowest.
const motionLevels = 5

// Controls are the settings of a camera in the order of the panel.
var Controls = []Control{
	{Property: "pan_cruise", Label: "Pan cruise", Group: Pan, Options: onOffOptions, Icon: "mdi:pan-horizontal"},
	{Property: "pan_speed", Label: "Motor speed", Group: Pan, Min: 1, Max: 3, Icon: "mdi:speedometer"},

	{Property: "night_vision", Label: "Night vision", Group: Picture, Options: []Option{
		{Value: "auto", Label: "Auto"}, {Value: "on", Label: "On"}, {Value: "off", Label: "Off"}}},
	{Property: "night_trigger", Label: "Auto turns on at", Group: Picture, Reported: true, Options: []Option{
		{Value: "dusk", Label: "Dusk", Hint: "Night vision on Auto switches on early, at dusk"},
		{Value: "dark", Label: "Dark", Hint: "Night vision on Auto switches on when it is dark"}}},
	{Property: "irled", Label: "IR LED", Group: Picture, Options: onOffOptions},
	{Property: "ir_range", Label: "IR range", Group: Picture, Reported: true, Options: []Option{
		{Value: "far", Label: "Far", Hint: "The far IR LEDs only"},
		{Value: "near", Label: "Near", Hint: "The near IR LEDs only"},
		{Value: "off", Label: "Off"}}},
	{Property: "hor_flip", Label: "Flip horizontal", Group: Picture, Options: onOffOptions},
	{Property: "ver_flip", Label: "Flip vertical", Group: Picture, Options: onOffOptions},
	{Property: "rotate", Label: "Rotate 180\u00b0", Group: Picture, Options: onOffOptions, Icon: "mdi:rotate-3d-variant"},
	{Property: "time_watermark", Label: "Date and time", Group: Picture, Options: onOffOptions, Icon: "mdi:clock-outline"},
	{Property: "logo_watermark", Label: "Logo", Group: Picture, Options: onOffOptions, Icon: "mdi:watermark"},
	{Property: "wdr", Label: "Wide dynamic range", Group: Picture, Options: onOffOptions, Icon: "mdi:hdr"},
	{Property: "bitrate", Label: "Bitrate", Group: Picture, Min: 1, Max: 1000, Unit: "kbps"},
	{Property: "fps", Label: "FPS", Group: Picture, Min: 1, Max: 30},

	{Property: "motion_detection", Label: "Motion detection", Group: Motion, Options: onOffOptions},
	{Property: "motion_sensitivity", Label: "Motion sensitivity", Group: Motion, Min: 1, Max: 100, Unit: "%", Icon: "mdi:motion-sensor"},
	{Property: "motion_level", Label: "Motion sensitivity", Group: Motion, Min: 1, Max: motionLevels, Icon: "mdi:motion-sensor"},
	{Property: "motion_tagging", Label: "Motion tagging", Group: Motion, Options: onOffOptions},
	{Property: "motion_tracking", Label: "Motion tracking", Group: Motion, Options: onOffOptions, Icon: "mdi:radar"},
	{Property: "sound_detection", Label: "Sound detection", Group: Motion, Options: onOffOptions, Icon: "mdi:ear-hearing"},
	{Property: "sound_sensitivity", Label: "Sound sensitivity", Group: Motion, Min: 1, Max: 100, Unit: "%", Icon: "mdi:volume-vibrate"},
	{Property: "warning_sound", Label: "Warning sound at motion", Group: Motion, Options: onOffOptions, Icon: "mdi:bullhorn"},
	{Property: "warning_tone", Label: "Warning type", Group: Motion, Options: warningTones, Icon: "mdi:bullhorn"},
	{Property: "warning_interval", Label: "Warning interval", Group: Motion, Options: warningIntervals, Icon: "mdi:timer-outline"},
	{Property: "notifications", Label: "Notifications", Group: Motion, Options: onOffOptions},

	{Property: "spotlight", Label: "Spotlight", Group: Light, Options: onOffOptions},
	{Property: "spotlight_brightness", Label: "Spotlight brightness", Group: Light, Min: 1, Max: 100, Unit: "%", Icon: "mdi:brightness-6"},
	{Property: "siren_light", Label: "Flash with the siren", Group: Light, Options: onOffOptions, Icon: "mdi:alarm-light"},
	{Property: "motion_light", Label: "Light on at motion", Group: Light, Options: onOffOptions, Icon: "mdi:motion-sensor"},
	{Property: "motion_light_time", Label: "Light time at motion", Group: Light, Options: lightTimes, Icon: "mdi:timer-outline"},
	{Property: "light_for", Label: "Light on for", Group: Light, Min: 1, Max: 900, Unit: "s"},
	{Property: "ambient_light", Label: "Ambient light", Group: Light, Options: onOffOptions, Icon: "mdi:wall-sconce-flat"},
	{Property: "ambient_brightness", Label: "Ambient brightness", Group: Light, Min: 1, Max: 100, Unit: "%", Icon: "mdi:brightness-5"},
	{Property: "bulb", Label: "Bulb", Group: Light, Options: onOffOptions},
	{Property: "bulb_brightness", Label: "Bulb brightness", Group: Light, Min: 1, Max: 100, Unit: "%"},
	{Property: "bulb_temperature", Label: "Bulb white", Group: Light, Min: 2700, Max: 6500, Step: 100, Unit: "K"},
	{Property: "bulb_color", Label: "Bulb color", Group: Light, Color: true},

	{Property: "status_light", Label: "Status light", Group: Device, Options: onOffOptions},
	{Property: "record_sound", Label: "Record sound", Group: Device, Options: onOffOptions, Icon: "mdi:microphone"},
	{Property: "speaker_volume", Label: "Speaker volume", Group: Device, Min: 0, Max: 100, Unit: "%", Icon: "mdi:volume-high"},
	{Property: "power_saving", Label: "Power saving", Group: Device, Options: onOffOptions, Icon: "mdi:leaf"},
	{Property: "quick_reply", Label: "Quick reply", Group: Device, Options: quickReplies, Icon: "mdi:message-reply-text", Press: true},
	{Property: "ring_chime", Label: "Ring as a chime, volume", Group: Device, Min: 1, Max: 100, Unit: "%", Press: true},
	{Property: "chime_type", Label: "House chime", Group: Device, Options: chimeTypes, Icon: "mdi:bell-cog"},
	{Property: "chime_length", Label: "Digital chime length", Group: Device, Min: 1, Max: 10, Unit: "s", Icon: "mdi:timer-outline"},
	{Property: "siren", Label: "Siren", Group: Device, Options: []Option{
		{Value: "on", Label: "On", Confirm: "Sound the siren?"}, {Value: "off", Label: "Off"}}},
	{Property: "garage_door", Label: "Garage door", Group: Device, Options: []Option{
		{Value: "open", Label: "Open", Confirm: "Open the garage door?"},
		{Value: "close", Label: "Close", Confirm: "Close the garage door? Make sure that nothing is in its way."}}},
}

// lightSetting says whether the property is of the camera's own light.
func lightSetting(property string) bool {
	return slices.Contains([]string{"spotlight", "spotlight_brightness", "siren_light"}, property)
}

func init() {
	for name, spec := range map[string]setting{
		"time_watermark":     onOffSetting("time_watermark", nil),
		"logo_watermark":     onOffSetting("logo_watermark", nil),
		"record_sound":       onOffSetting("record_sound", nil),
		"sound_detection":    onOffSetting("sound_detection", newAlarms),
		"motion_sensitivity": percentSetting("motion_sensitivity"),
		"sound_sensitivity":  percentSetting("sound_sensitivity"),
		"rotate":             {parse: parseWord, gwell: gwellSetting("rotate")},
		"wdr":                {parse: parseWord, gwell: gwellSetting("wdr")},
		"motion_level": {parse: parseNumber(1, motionLevels),
			gwell: func(ctx context.Context, g Gwell, info wyzeapi.CameraInfo, v value) error {
				return g.SetSetting(ctx, info.MAC, info.GwellLenses(), "motion_level", motionLevels-v.n)
			}},
		"motion_tracking": {parse: parseWord, cams: panCams,
			local: func(ctx context.Context, l Local, cam string, v value) error {
				return l.SetMotionTracking(ctx, cam, v.n == 1)
			},
			gwell: gwellSetting("motion_tracking")},
		"pan_cruise": {parse: parseWord, cams: panCams,
			local: func(ctx context.Context, l Local, cam string, v value) error {
				return l.SetPanCruise(ctx, cam, v.n == 1)
			},
			gwell: gwellSetting("pan_cruise")},
		"pan_speed": {parse: parseNumber(1, len(gwellSpeeds)),
			gwell: func(ctx context.Context, g Gwell, info wyzeapi.CameraInfo, v value) error {
				return g.SetSetting(ctx, info.MAC, info.GwellLenses(), "pan_speed", gwellSpeeds[v.n-1])
			}},
		"spotlight_brightness": {
			parse: parseNumber(1, 100),
			cams:  localBrightness,
			local: func(ctx context.Context, l Local, cam string, v value) error {
				return l.SetLight(ctx, cam, wyzectl.LightInfo{Brightness: &v.n})
			},
		},
		"siren_light": {
			parse: parseWord,
			cams:  integratedLight,
			local: func(ctx context.Context, l Local, cam string, v value) error {
				on := v.n == 1
				return l.SetLight(ctx, cam, wyzectl.LightInfo{FlashWithSiren: &on})
			},
		},
		"bulb":             {parse: parseWord},
		"bulb_brightness":  {parse: parseNumber(1, 100)},
		"bulb_temperature": {parse: parseNumber(2700, 6500)},
		"bulb_color":       {parse: parseColor},
		"speaker_volume":   {parse: parseNumber(0, 100)},
		"power_saving":     {parse: parseWord},

		"motion_light":       {parse: parseWord},
		"motion_light_time":  {parse: parseOption(lightTimes)},
		"light_for":          {parse: parseNumber(1, 900)},
		"ambient_light":      {parse: parseWord},
		"ambient_brightness": {parse: parseNumber(1, 100)},
		"garage_door": {parse: parseDoor,
			cloud: func(c Cloud, info wyzeapi.CameraInfo, v value) error { return c.MoveGarageDoor(info, v.n == 1) }},
		"warning_sound":    {parse: parseWord},
		"warning_tone":     {parse: parseOption(warningTones)},
		"warning_interval": {parse: parseOption(warningIntervals)},
		"ring_chime":       {parse: parseNumber(1, 100)},
		"chime_type":       {parse: parseOption(chimeTypes)},
		"chime_length":     {parse: parseNumber(1, 10)},
		"quick_reply": {parse: parseOption(quickReplies),
			gwell: func(ctx context.Context, g Gwell, info wyzeapi.CameraInfo, v value) error {
				n := slices.Index(info.QuickReplies(), v.publish)
				if n < 0 {
					return fmt.Errorf("%w %q for quick_reply", ErrInvalid, v.publish)
				}
				return g.QuickReply(ctx, info.MAC, n)
			}},
	} {
		settings[name] = spec
	}
}

// gwellSpeeds is what a GW_PANOG takes for pan_speed 1 to 3.
var gwellSpeeds = []int{1, 6, 10}

func onOffSetting(name string, cams func(wyzeapi.CameraInfo) bool) setting {
	return setting{
		parse: parseWord,
		cams:  cams,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetSwitch(ctx, cam, name, v.n == 1)
		},
		gwell: gwellSetting(name),
	}
}

func percentSetting(name string) setting {
	return setting{
		parse: parseNumber(1, 100),
		cams:  newAlarms,
		local: func(ctx context.Context, l Local, cam string, v value) error {
			return l.SetPercent(ctx, cam, name, v.n)
		},
		gwell: func(ctx context.Context, g Gwell, info wyzeapi.CameraInfo, v value) error {
			return g.SetSetting(ctx, info.MAC, info.GwellLenses(), name, v.n)
		},
	}
}

// newAlarms is false for the cameras with the old alarm commands, whose
// sensitivity has another scale. go2rtc refuses them too.
func newAlarms(info wyzeapi.CameraInfo) bool {
	return !slices.Contains([]string{"WYZEDB3", "WVOD1", "HL_WCO2", "WYZEC1"}, info.Model)
}

// integratedLight is the cameras whose light settings go over TUTK.
func integratedLight(info wyzeapi.CameraInfo) bool {
	return info.Model == "HL_CFL2" || info.Model == "HL_BC"
}

// localBrightness is the cameras whose light level goes over TUTK.
func localBrightness(info wyzeapi.CameraInfo) bool {
	return integratedLight(info) || info.HasFloodlightKit()
}

func panCams(info wyzeapi.CameraInfo) bool { return info.IsPanCam() }

// parseOption takes the value of one of options.
func parseOption(options []Option) func(string) (value, bool) {
	return func(raw string) (value, bool) {
		word := strings.ToLower(strings.TrimSpace(raw))
		return value{publish: word}, slices.ContainsFunc(options, func(o Option) bool { return o.Value == word })
	}
}

var colorPattern = regexp.MustCompile(`^#[0-9a-f]{6}$`)

// parseColor takes #rrggbb.
func parseColor(raw string) (value, bool) {
	c := strings.ToLower(strings.TrimSpace(raw))
	return value{publish: c}, colorPattern.MatchString(c)
}

// ParamValues turns the K10020 values of the settings in this file into
// their published values. A setting that the camera does not report is
// absent.
func ParamValues(params map[string]any) map[string]string {
	out := map[string]string{}
	for id, name := range map[string]string{
		"8": "time_watermark", "15": "sound_detection", "26": "record_sound", "47": "logo_watermark",
	} {
		switch n, _ := paramInt(params[id]); n {
		case 1:
			out[name] = "on"
		case 2:
			out[name] = "off"
		}
	}
	for id, name := range map[string]string{"23": "motion_sensitivity", "24": "sound_sensitivity"} {
		// The camera's scale is 1 to 255.
		if n, ok := paramInt(params[id]); ok && n >= 1 && n <= 255 {
			out[name] = strconv.Itoa((n*100 + 254) / 255)
		}
	}
	return out
}

// GwellValues turns the settings that gwell-proxy read into the published
// values of the settings that the camera takes over Gwell.
func GwellValues(info wyzeapi.CameraInfo, read map[string]int) map[string]string {
	out := map[string]string{}
	for name, n := range read {
		if !info.HasGwellSetting(name) {
			continue
		}
		words := []string{"off", "on"}
		switch name {
		case "motion_sensitivity":
			out[name] = strconv.Itoa(n)
			continue
		case "motion_level":
			out[name] = strconv.Itoa(motionLevels - n)
			continue
		case "pan_speed":
			if i := slices.Index(gwellSpeeds, n); i >= 0 {
				out[name] = strconv.Itoa(i + 1)
			}
			continue
		case "night_vision":
			words = []string{"auto", "off", "on"}
		case "night_trigger":
			words = []string{string(wyzectl.NightTriggerDark), string(wyzectl.NightTriggerDusk)}
		}
		if n >= 0 && n < len(words) {
			out[name] = words[n]
		}
	}
	return out
}

// LightValues turns the state of the light of a camera of model into the
// published values. The brightness of an HL_CAM4 comes from the cloud, which
// also takes the command.
func LightValues(model string, info wyzectl.LightInfo) map[string]string {
	out := map[string]string{}
	word := func(name string, on *bool) {
		if on != nil {
			out[name] = "off"
			if *on {
				out[name] = "on"
			}
		}
	}
	word("spotlight", info.On)
	word("siren_light", info.FlashWithSiren)
	if info.Brightness != nil && model != "HL_CAM4" {
		out["spotlight_brightness"] = strconv.Itoa(*info.Brightness)
	}
	return out
}

// paramInt reads a JSON number or numeric string.
func paramInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), x == float64(int(x))
	case string:
		n, err := strconv.Atoi(x)
		return n, err == nil
	}
	return 0, false
}
