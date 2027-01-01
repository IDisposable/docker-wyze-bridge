package wyzeapi

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// valueForm is how the devicemgmt service takes the value of a setting.
type valueForm int

const (
	formBool   valueForm = iota // JSON boolean for "on" and "off"
	formWord                    // the setting's own word
	formNumber                  // JSON number
	formAngle                   // 180 for "on", 0 for "off"
	formColor                   // "0xRRGGBB" for "#rrggbb"
	formIndex                   // place of the word in words, from 0
)

// cloudSetting is the property of a setting. It needs no iid.
type cloudSetting struct {
	group, prop string
	form        valueForm
	words       []string // for formIndex
	// with is written in the same request, to select the mode that uses the
	// value. For a function it is the other arguments.
	with map[string]any
	// function is run with the value as its argument prop. The service has no
	// value to read for it.
	function string
}

// encode returns the value for the service; ok is false for one that the
// form does not take.
func (s cloudSetting) encode(value string) (v any, ok bool) {
	switch s.form {
	case formWord:
		return value, value != ""
	case formNumber:
		n, err := strconv.Atoi(value)
		return n, err == nil
	case formColor:
		hex, ok := strings.CutPrefix(value, "#")
		return "0x" + strings.ToUpper(hex), ok && len(hex) == 6
	case formIndex:
		i := slices.Index(s.words, value)
		return i, value != "" && i >= 0
	}
	on := value == "on"
	if !on && value != "off" {
		return nil, false
	}
	if s.form == formAngle {
		if on {
			return 180, true
		}
		return 0, true
	}
	return on, true
}

// decode is the reverse of encode for a value that the service reports; ""
// is not known.
func (s cloudSetting) decode(v any) string {
	switch s.form {
	case formNumber:
		if n := asInt(v); n != nil {
			return strconv.Itoa(*n)
		}
		return ""
	case formAngle:
		n := asInt(v)
		switch {
		case n == nil:
			return ""
		case *n == 180:
			return "on"
		}
		return "off"
	case formColor:
		hex, _ := v.(string)
		hex = strings.TrimPrefix(strings.ToLower(hex), "0x")
		if n, err := strconv.ParseUint(hex, 16, 24); err != nil || len(hex) != 6 || n > 0xFFFFFF {
			return ""
		}
		return "#" + hex
	case formIndex:
		if n := asInt(v); n != nil && *n >= 0 && *n < len(s.words) {
			return s.words[*n]
		}
		return ""
	}
	if on := optBool(v); on != nil {
		if *on {
			return "on"
		}
		return "off"
	}
	if word, ok := v.(string); ok && s.form == formWord {
		return word
	}
	return ""
}

// settingSet is the settings of one model, by the MQTT name.
type settingSet map[string]cloudSetting

// baseSettings lists the settings that each model has. LED is the status
// light.
func baseSettings(led cloudSetting, more ...settingSet) settingSet {
	m := settingSet{
		"night_vision":   {group: "camera", prop: "night-shot", form: formWord},
		"motion_tagging": {group: "motion-detection", prop: "motion-tag"},
		"status_light":   led,
	}
	for _, s := range more {
		maps.Copy(m, s)
	}
	return m
}

// mergeSettings is for a model with no settings of baseSettings.
func mergeSettings(sets ...settingSet) settingSet {
	m := settingSet{}
	for _, s := range sets {
		maps.Copy(m, s)
	}
	return m
}

// newSettings is baseSettings with the picture and sound settings.
func newSettings(led cloudSetting, more ...settingSet) settingSet {
	return baseSettings(led, append(more, picture)...)
}

var (
	ledOn   = cloudSetting{group: "indicator-light", prop: "on"}
	ledMode = cloudSetting{group: "indicator-light", prop: "mode", form: formWord}

	// The motion sensitivity is 1 to 100.
	picture = settingSet{
		"motion_sensitivity": {group: "motion-detection", prop: "sensitivity-motion", form: formNumber},
		"record_sound":       {group: "camera", prop: "sound-collection-on"},
		"time_watermark":     {group: "camera", prop: "time-watermark"},
		"logo_watermark":     {group: "camera", prop: "logo-watermark"},
	}
	irLights = settingSet{"irled": {group: "camera", prop: "infrared-mode"}}
	// nightTrigger is the light level at which "auto" night vision starts:
	// "dusk" or "dark".
	nightTrigger = settingSet{"night_trigger": {group: "camera", prop: "night-shot-condition", form: formWord}}
	rotation     = settingSet{"rotate": {group: "camera", prop: "rotate-angle", form: formAngle}}
	powerSaving  = settingSet{"power_saving": {group: "battery", prop: "power-saving"}}
	wdr          = settingSet{"wdr": {group: "camera", prop: "wdr"}}
	soundAlarm   = settingSet{"sound_detection": {group: "sound-detection", prop: "on"}}
	volume       = settingSet{"speaker_volume": {group: "camera", prop: "volume", form: formNumber}}

	// The camera follows a person with tracking-ai and each movement with
	// tracking.
	tracking = settingSet{"motion_tracking": {group: "camera-pnt", prop: "tracking", with: map[string]any{"tracking-ai": false}}}
	aiTrack  = settingSet{"motion_tracking": {group: "camera-pnt", prop: "tracking-ai"}}

	panScan = settingSet{"pan_cruise": {group: "camera-pnt", prop: "scan"}}

	// warningSwitch is the sound that the camera makes at motion. The
	// models with warnings also have its kind, and the shortest time between
	// two sounds.
	warningSwitch = settingSet{"warning_sound": {group: "motion-detection", prop: "motion-warning-switch"}}
	warnings      = settingSet{
		"warning_sound":    warningSwitch["warning_sound"],
		"warning_tone":     {group: "motion-detection", prop: "motion-warning-sound", form: formIndex, words: warningTones},
		"warning_interval": {group: "motion-detection", prop: "motion-warning-interval", form: formIndex, words: warningIntervals},
	}

	warningTones     = []string{"voice", "tone"}
	warningIntervals = []string{"10", "30", "60", "once"}

	// lightFor turns the spotlight on for a number of seconds.
	lightFor = settingSet{"light_for": {group: "spotlight", prop: "secs", form: formNumber, function: "turn-on-for"}}

	// chime rings the camera as a chime does. The value is the volume.
	chime = settingSet{"ring_chime": {group: "chime", prop: "volume", form: formNumber, function: "ring", with: map[string]any{"ringtone": "1"}}}

	// houseChime is the chime of the house that the doorbell wires are
	// connected to, and the seconds that a digital one sounds.
	houseChime = settingSet{
		"chime_type":   {group: "chime", prop: "chime-type", form: formWord},
		"chime_length": {group: "chime", prop: "ring-tone-length", form: formNumber},
	}

	// The numbers of the replies start at 1.
	quickReply = settingSet{"quick_reply": {group: "doorbell", prop: "voice_id", form: formIndex, function: "doorbell-quickreply",
		words: append([]string{""}, quickReplies[:3]...)}}

	bulb = settingSet{
		"bulb":             {group: "bulb", prop: "on"},
		"bulb_brightness":  {group: "bulb", prop: "brightness", form: formNumber},
		"bulb_color":       {group: "bulb", prop: "color", form: formColor, with: map[string]any{"light-mode": "color"}},
		"bulb_temperature": {group: "bulb", prop: "color-temperature", form: formNumber, with: map[string]any{"light-mode": "temperature"}},
	}
)

// lightSettings are the settings of a spotlight or floodlight.
func lightSettings(group, flash string) settingSet {
	return mergeSettings(lightBrightness(group), settingSet{"siren_light": {group: group, prop: flash}})
}

func lightBrightness(group string) settingSet {
	return settingSet{"spotlight_brightness": {group: group, prop: "brightness", form: formNumber}}
}

// motionLight is the light that motion turns on: its switch, and the seconds
// that it stays on.
func motionLight(group, on, seconds string) settingSet {
	return mergeSettings(settingSet{"motion_light": {group: group, prop: on}}, motionLightTime(group, seconds))
}

func motionLightTime(group, seconds string) settingSet {
	return settingSet{"motion_light_time": {group: group, prop: seconds, form: formNumber}}
}

// ambientLight is the floodlight as a night light, with its own brightness.
func ambientLight(on, brightness string) settingSet {
	return settingSet{
		"ambient_light":      {group: "floodlight", prop: on},
		"ambient_brightness": {group: "floodlight", prop: brightness, form: formNumber},
	}
}

// panSpeed is the speed of the motor, 1 to 3.
func panSpeed(group string) settingSet {
	return settingSet{"pan_speed": {group: group, prop: "moving-speed", form: formNumber}}
}

func soundSensitivity(group, prop string) settingSet {
	return settingSet{"sound_sensitivity": {group: group, prop: prop, form: formNumber}}
}

// extraSettings are the devicemgmt settings of the models whose state and
// other commands are not on that service, from a firmware ("" is each one).
var extraSettings = map[string]struct {
	from     string
	settings settingSet
}{
	"HL_BC":          {settings: warnings},
	"HL_CFL2":        {from: "4.53.6.736", settings: warnings},
	"HL_CAM4":        {settings: chime},
	"HL_PAN3":        {settings: chime},
	"WYZE_CAKP2JFUS": {settings: chime},
}

// deviceSettings are the settings of the camera on the devicemgmt service.
func (c CameraInfo) deviceSettings() settingSet {
	if spec, ok := deviceMgmtModels[c.Model]; ok {
		return spec.settings
	}
	if extra := extraSettings[c.Model]; c.firmwareFrom(extra.from) {
		return extra.settings
	}
	return nil
}

// HasCloudSettings says whether GetDeviceSettings reads something for the
// camera. The settings of PropSettings do not count.
func (c CameraInfo) HasCloudSettings() bool {
	for _, set := range c.deviceSettings() {
		if set.function == "" {
			return true
		}
	}
	return false
}

// HasCloudSetting says whether SetDeviceSetting takes the setting for the
// camera.
func (c CameraInfo) HasCloudSetting(name string) bool {
	_, ok := c.deviceSettings()[name]
	if !ok {
		_, ok = propSettings[c.Model][name]
	}
	return ok || name == "quick_reply" && c.repliesByAction()
}

// SetDeviceSetting writes a cloud setting of a camera: "on" or "off", a
// number, "#rrggbb", or a word of the setting ("auto" for night_vision,
// "dusk" and "dark" for night_trigger).
func (c *Client) SetDeviceSetting(cam CameraInfo, name, value string) error {
	if set, ok := propSettings[cam.Model][name]; ok {
		v, ok := set.encode(value)
		if !ok {
			return errBadSetting(name, value)
		}
		return c.SetProperty(cam, set.pid, v)
	}
	if name == "quick_reply" && cam.repliesByAction() {
		return c.quickReply(cam, value)
	}
	set, ok := cam.deviceSettings()[name]
	if !ok {
		return ErrNotSupported
	}
	v, ok := set.encode(value)
	if !ok {
		return errBadSetting(name, value)
	}
	if set.function != "" {
		in := map[string]any{set.prop: v}
		maps.Copy(in, set.with)
		return c.deviceMgmtRun(cam, map[string]any{
			"name":      set.group,
			"functions": []any{map[string]any{"name": set.function, "in": in}},
		})
	}
	props := []any{}
	for _, prop := range slices.Sorted(maps.Keys(set.with)) {
		props = append(props, map[string]any{"prop": prop, "value": set.with[prop]})
	}
	props = append(props, map[string]any{"prop": set.prop, "value": v})
	return c.deviceMgmtRun(cam, map[string]any{"name": set.group, "properties": props})
}

// GetDeviceSettings reads the settings of a camera on the devicemgmt service.
// A setting that the camera does not report is absent.
func (c *Client) GetDeviceSettings(cam CameraInfo) (map[string]string, error) {
	if !cam.HasCloudSettings() {
		return nil, ErrNotSupported
	}
	settings := cam.deviceSettings()
	var props []deviceProp
	for _, set := range settings {
		if set.function == "" {
			props = append(props, deviceProp{set.group, set.prop})
		}
	}
	values, err := c.readProps(cam, props, nil)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for name, set := range settings {
		if v := set.decode(values[deviceProp{set.group, set.prop}]); v != "" {
			out[name] = v
		}
	}
	return out, nil
}
