package wyzeapi

import (
	"slices"
	"strconv"
)

// propSetting is a setting that is a P-id of the cloud property list.
type propSetting struct {
	pid string
	// words are the setting's words, each at the index of its number in the
	// cloud. nil is a number.
	words []string
	// full is the camera's number for 100 percent, for a setting in percent.
	full int
}

// propSettings are the settings of the models that keep them in the property
// list, by the MQTT name. Tested on an HL_CAM4 4.52.17.44: the camera has a
// new value after some seconds. A new brightness also turns its light on.
var propSettings = map[string]map[string]propSetting{
	"HL_CAM4": {
		"spotlight_brightness": {pid: "P1067", full: 255},
		"motion_light":         {pid: "P1069", words: []string{"", "on", "off"}},
		"motion_light_time":    {pid: "P1070"},
		"warning_sound":        {pid: "P1075", words: []string{"off", "on"}},
		"warning_tone":         {pid: "P1076", words: warningTones},
		"warning_interval":     {pid: "P1077", words: warningIntervals},
	},
}

// encode returns the value for the cloud; ok is false for one that the
// setting does not take.
func (s propSetting) encode(value string) (v string, ok bool) {
	if s.words != nil {
		i := slices.Index(s.words, value)
		return strconv.Itoa(i), value != "" && i >= 0
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return "", false
	}
	if s.full > 0 {
		if n < 1 || n > 100 {
			return "", false
		}
		// Rounded up, so that the same percent reads back.
		n = (n*s.full + 99) / 100
	}
	return strconv.Itoa(n), true
}

// decode is the reverse of encode; "" is not known.
func (s propSetting) decode(v string) string {
	n, err := strconv.Atoi(v)
	switch {
	case err != nil || n < 0:
		return ""
	case s.words != nil:
		if n < len(s.words) {
			return s.words[n]
		}
		return ""
	case s.full > 0:
		if n < 1 || n > s.full {
			return ""
		}
		return strconv.Itoa(max(1, n*100/s.full))
	}
	return strconv.Itoa(n)
}

// PropSettings reads the settings of the camera out of its cloud property
// list. A setting that the list does not have is absent.
func (c CameraInfo) PropSettings(props map[string]string) map[string]string {
	out := map[string]string{}
	for name, set := range propSettings[c.Model] {
		if v := set.decode(props[set.pid]); v != "" {
			out[name] = v
		}
	}
	return out
}
