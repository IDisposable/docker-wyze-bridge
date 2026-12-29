package config

import "slices"

// Options that a user can save on a camera's page. A saved option wins over
// the per-camera environment variable. An empty value goes back to it.
const (
	OptAutoWake    = "auto_wake"
	OptAudio       = "audio"
	OptSnapshot    = "snapshot"
	OptRecord      = "record"
	OptSubstream   = "substream"
	OptPTZInvert   = "ptz_invert"
	OptSplitLenses = "split_lenses"
	OptStraighten  = "straighten"
)

var camOptions = map[string][]string{
	OptAutoWake:    {"on", "off"},
	OptAudio:       {"on", "off"},
	OptSnapshot:    {"on", "off"},
	OptRecord:      {"on", "off"},
	OptSubstream:   {"h264", "sd", "off"},
	OptPTZInvert:   {PTZInvertYes, PTZInvertNo, PTZInvertFollow},
	OptSplitLenses: {"on", "off"},
	OptStraighten:  {"on", "off"},
}

// ValidCamOption says whether option exists and takes value.
func ValidCamOption(option, value string) bool {
	values, ok := camOptions[option]
	return ok && (value == "" || slices.Contains(values, value))
}

// SetSavedOptions replaces the saved options of a camera. Options and values
// that do not exist are ignored.
func (c *Config) SetSavedOptions(camName string, options map[string]string) {
	var ov CamOverride
	for option, value := range options {
		if value == "" || !ValidCamOption(option, value) {
			continue
		}
		on := value == "on"
		switch option {
		case OptAutoWake:
			ov.AutoWake = &on
		case OptAudio:
			ov.Audio = &on
		case OptSnapshot:
			ov.Snapshot = &on
		case OptRecord:
			ov.Record = &on
		case OptSubstream:
			// All three, so that no environment variable adds to the choice.
			width, codec, sd := 0, "none", value == "sd"
			if value == "h264" {
				codec = value
			}
			ov.SubstreamWidth, ov.SubstreamCodec, ov.Substream = &width, &codec, &sd
		case OptPTZInvert:
			ov.PTZInvert = value
		case OptSplitLenses:
			ov.SplitLenses = &on
		}
	}
	c.savedMu.Lock()
	defer c.savedMu.Unlock()
	if c.saved == nil {
		c.saved = make(map[string]CamOverride)
	}
	c.saved[normalizeCamName(camName)] = ov
}

// override is the per-camera settings of a camera: the saved options over
// CamOverrides.
func (c *Config) override(camName string) CamOverride {
	key := normalizeCamName(camName)
	ov := c.CamOverrides[key]
	c.savedMu.RLock()
	saved := c.saved[key]
	c.savedMu.RUnlock()
	if saved.AutoWake != nil {
		ov.AutoWake = saved.AutoWake
	}
	if saved.Audio != nil {
		ov.Audio = saved.Audio
	}
	if saved.Snapshot != nil {
		ov.Snapshot = saved.Snapshot
	}
	if saved.Record != nil {
		ov.Record = saved.Record
	}
	if saved.Substream != nil {
		ov.SubstreamWidth, ov.SubstreamCodec, ov.Substream = saved.SubstreamWidth, saved.SubstreamCodec, saved.Substream
	}
	if saved.PTZInvert != "" {
		ov.PTZInvert = saved.PTZInvert
	}
	if saved.SplitLenses != nil {
		ov.SplitLenses = saved.SplitLenses
	}
	return ov
}

// Defaults is a view of c with no saved options, for the Cam* readers: what
// a camera gets when its options are all on default.
func (c *Config) Defaults() *Config {
	return &Config{
		CamOverrides:       c.CamOverrides,
		Audio:              c.Audio,
		RecordAll:          c.RecordAll,
		SubstreamWidth:     c.SubstreamWidth,
		SubstreamCodec:     c.SubstreamCodec,
		Substream:          c.Substream,
		SplitLenses:        c.SplitLenses,
		SnapshotCameras:    c.SnapshotCameras,
		noSubstreamPresets: c.noSubstreamPresets,
	}
}
