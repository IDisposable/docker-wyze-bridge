package wyzeapi

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
)

// ModelSpec is the routing + UI metadata for a single Wyze product
// code. New camera = one row in modelRegistry + a README table row.
type ModelSpec struct {
	Name string
	// IsGwell: uses Wyze's Gwell/IoTVideo control plane. A model that
	// streams over WebRTC all the same also sets IsWebRTCStreamer.
	IsGwell bool
	// IsGwellP2P: streams via gwell-proxy, also when the Wyze cloud
	// reports an empty LAN IP.
	IsGwellP2P bool
	// IsWebRTCStreamer: streams via Wyze's mars-webcsrv KVS signaling
	// (go2rtc's native #format=wyze source).
	IsWebRTCStreamer bool
	IsPan            bool
	// FixedResolution: go2rtc sends no SetResolution (K10052), so the
	// SD channel is the same stream as HD.
	FixedResolution bool
	// LocalLight: an integrated light that go2rtc switches over TUTK
	// (K10790; HL_CAM4 K10822). The cloud accepts the command and the
	// light does not change.
	LocalLight bool
	// LightPID: the cloud property that shows a built-in light, 1 on and
	// 2 off. "" is P1056. A write to it does not switch the light.
	LightPID string
	// NoLight: no built-in light. An accessory can still add one.
	NoLight bool
	// PTZUpsideDown: the motor directions are the ones of a camera that
	// hangs upside down with the picture flipped. While the picture is not
	// flipped, left is right and up is down.
	PTZUpsideDown bool
	// PortSweep: the camera does not answer discovery on UDP 32761, so
	// go2rtc sweeps for its port (sweep=true).
	PortSweep bool
	// HDProfile: the WebRTC profile go2rtc asks for at quality hd when
	// WEBRTC_PROFILE is not set.
	HDProfile string
	// WebRTCWakeup: the cloud must wake the camera before it answers a
	// WebRTC offer.
	WebRTCWakeup bool
	// NoWebRTC: Wyze has no WebRTC (KVS) route for the model, so
	// failures of its own route do not promote it to WebRTC.
	NoWebRTC bool
	// GwellLenses: the lens count of the camera's Gwell night view
	// setting, which gwell-proxy writes over a Gwell control session.
	// 0 is no Gwell settings.
	GwellLenses int
	// GwellReset: gwell-proxy can send the camera's position reset.
	GwellReset bool
	// StackedLenses: over Gwell, the camera sends the pictures of this many
	// lenses in one picture, from top to bottom. 0 is one picture for each
	// lens, or one lens.
	StackedLenses int
	// LensHeights: the lines of the top and the bottom picture of
	// StackedLenses. Zero is two pictures of the same height.
	LensHeights [2]int
	// LensCurve: the two factors that make the picture of a very wide lens
	// flat (camera.Manager.Straighten). Zero is no correction.
	LensCurve [2]float64
	// IsLake: streams over Agora RTC, which Wyze calls Lake. It has
	// priority over the other path flags.
	IsLake bool
	// LakeResolution: the camera::resolution value of the camera's top
	// resolution. "" is 2k.
	LakeResolution string
	// LakeCodec: the video codec of the camera's channel, h264 or h265. ""
	// is h265.
	LakeCodec string
	// LakeSealed: the camera ignores data stream commands that are not
	// encrypted.
	LakeSealed bool
	// LakeWakeup: the cloud must wake the camera before it joins the
	// channel.
	LakeWakeup bool
	// LakeAudioUID: the Agora uid that sends the camera's sound, when it is
	// not the uid of the video. 0 is the same uid.
	LakeAudioUID int
	// LakeSiren: the lowest firmware that takes the siren command on the
	// live Lake session. "0" is each firmware, "" is none.
	LakeSiren string
	// LakeLight: the property that switches the light on the live Lake
	// session, from firmware LakeLightFrom ("" is each firmware).
	LakeLight, LakeLightFrom string
	// QuickReplies: how many of quickReplies the doorbell has, from firmware
	// QuickRepliesFrom ("" is each firmware).
	QuickReplies     int
	QuickRepliesFrom string
	// Battery: the camera can run on a battery and reports its level.
	Battery bool
	// Doorbell: the camera has a doorbell button.
	Doorbell bool
}

// modelRegistry is the single source of truth for per-model routing.
var modelRegistry = map[string]ModelSpec{
	"WYZEC1":         {Name: "V1", FixedResolution: true, NoLight: true},
	"WYZEC1-JZ":      {Name: "V2", NoLight: true},
	"WYZE_CAKP2JFUS": {Name: "V3", NoWebRTC: true},
	"HL_CAM4":        {Name: "V4", LocalLight: true, LightPID: "P1063"},
	"HL_CAM3P":       {Name: "V3 Pro"},
	"WYZECP1_JEF":    {Name: "Pan", IsPan: true, NoLight: true},
	"HL_PAN2":        {Name: "Pan V2", IsPan: true, NoLight: true},
	"HL_PAN3":        {Name: "Pan V3", IsPan: true, NoLight: true, PTZUpsideDown: true},
	"HL_PANP":        {Name: "Pan Pro", IsPan: true},
	// Lake cameras: 2k gives 3840x2160 on HL_PAN4. HL_BCP stays at
	// 640x360 with 2k; 2.5k gives 2560x1440. HL_BCP sends video as uid 1
	// and sound as uid 3; uid 1 has an audio stream too, with no packets.
	// ME_WCO3 and ME_DB1 do the same.
	"HL_PAN4": {Name: "Pan v4", IsLake: true, IsPan: true, LakeLight: "spotlight::on", LakeLightFrom: "4.70.0.920"},
	"HL_BCP":  {Name: "Bulb Cam Pan", IsLake: true, IsPan: true, LakeResolution: "2.5k", LakeSealed: true, LakeAudioUID: 3, LakeSiren: "0", LakeLight: "floodlight::on"},
	"ME_WCO3": {Name: "Solar Cam Pan", IsLake: true, IsPan: true, LakeAudioUID: 3, LakeWakeup: true, Battery: true, LakeSiren: "2.0.0.1708", LakeLight: "spotlight::on", LakeLightFrom: "2.0.0.1160"},
	"ME_DB1":  {Name: "Battery Video Doorbell", IsLake: true, LakeResolution: "hd", LakeCodec: "h264", LakeAudioUID: 3, LakeWakeup: true, Battery: true, LakeSiren: "1.0.0.1708", QuickReplies: 3, Doorbell: true},
	// Not tested on a camera.
	"ME_BTC":   {Name: "Battery Cam Solar", IsLake: true, LakeSealed: true, LakeWakeup: true, Battery: true, LakeSiren: "0", LakeLight: "spotlight::on"},
	"HL_CAM4B": {Name: "V4 Lite", IsLake: true, LakeSealed: true, LakeSiren: "0", LakeLight: "spotlight::on"},
	"HL_BC2":   {Name: "Bulb Cam 2", IsLake: true, LakeSealed: true, LakeSiren: "0", LakeLight: "floodlight::on"},
	"HL_CFL2":  {Name: "Floodlight V2", LocalLight: true, PortSweep: true},
	// Bulb Cam: TUTK discovery times out (IOTC_ER_TIMEOUT) and
	// get_streams returns a mars-webcsrv URL. It sends 640x360 until a
	// viewer asks for a higher profile; 2k gives 2304x1296.
	"HL_BC":   {Name: "Bulb Cam", IsWebRTCStreamer: true, LocalLight: true, HDProfile: "2k"},
	"WYZEDB3": {Name: "Doorbell", QuickReplies: 3, Doorbell: true},
	"HL_DB2":  {Name: "Doorbell V2", QuickReplies: 3, Doorbell: true},
	// Gwell cameras. ModelSpecFor gives a GW_ code with no row here the
	// Gwell P2P route.
	// Both routes work on GW_BE1 (FW 1.0.77). Gwell gives the full
	// 1440x1440 picture and 16 kHz sound; WebRTC gives 1440x800, cut at the
	// top and the bottom, and 8 kHz.
	"GW_BE1":  {Name: "Doorbell Pro", IsGwell: true, IsGwellP2P: true, Battery: true, GwellLenses: 1, LensCurve: [2]float64{-0.7071, 0.5}, QuickReplies: 3, QuickRepliesFrom: "1.0.64", Doorbell: true},
	"AN_RDB1": {Name: "Doorbell Pro 2", IsGwell: true, IsWebRTCStreamer: true, Doorbell: true},
	// The Doorbell Duo connects over WebRTC but sends no media. Gwell gives
	// the two lenses in one 1600x2280 picture: the street, then the doorstep,
	// which is not as high.
	"GW_DBD": {Name: "Doorbell Duo", IsGwell: true, IsGwellP2P: true, Battery: true, GwellLenses: 2, StackedLenses: 2, LensHeights: [2]int{1200, 1080}, QuickReplies: 5, Doorbell: true},
	// OG (FW 1.1.0.123) does not answer a WebRTC offer, and the cloud
	// relay drops the session: LAN-direct only.
	"GW_GC1":   {Name: "OG", IsGwell: true, IsGwellP2P: true, NoWebRTC: true, GwellLenses: 1},
	"GW_GC2":   {Name: "OG 3X", IsGwell: true, IsGwellP2P: true, GwellLenses: 1},
	"GW_GC1B":  {Name: "OG Light", IsGwell: true, IsGwellP2P: true, GwellLenses: 1},
	"GW_OG2":   {Name: "OG v2", IsGwell: true, IsGwellP2P: true, GwellLenses: 1},
	"GW_WBDC":  {Name: "Window Bird Cam", IsGwell: true, IsGwellP2P: true, GwellLenses: 1},
	"GW_WC":    {Name: "Window Cam", IsGwell: true, IsGwellP2P: true, GwellLenses: 1},
	"GW_PANOG": {Name: "Cam Pan Lite", IsGwell: true, IsGwellP2P: true, IsPan: true, GwellLenses: 1},
	// Both routes work on GW_DUO. Gwell gives the two lenses in one
	// 2304x2592 picture. WebRTC gives a small picture of one lens in the
	// picture of the other.
	"GW_DUO":  {Name: "Cam Pan Duo", IsGwell: true, IsGwellP2P: true, IsPan: true, GwellLenses: 2, StackedLenses: 2, GwellReset: true},
	"WVOD1":   {Name: "Outdoor", Battery: true},
	"HL_WCO2": {Name: "Outdoor V2", Battery: true},
	"LD_CFP":  {Name: "Floodlight Pro", IsWebRTCStreamer: true},
	// Not tested on a camera.
	"AN_RSCW": {Name: "Battery Cam Pro", IsWebRTCStreamer: true, WebRTCWakeup: true, Battery: true},
}

// ModelSpecFor returns the registry entry for a model code. A code that
// is not registered gets the Gwell P2P route when it starts with GW_,
// else the zero spec (TUTK).
func ModelSpecFor(model string) ModelSpec {
	spec, ok := modelRegistry[model]
	if !ok && strings.HasPrefix(model, "GW_") {
		return ModelSpec{IsGwell: true, IsGwellP2P: true}
	}
	return spec
}

// RegisterModel adds or replaces a row in modelRegistry. Used by main
// at startup to apply MODEL_OVERRIDES so operators can add a brand-new
// Wyze model code or flip flags on an existing one without recompiling.
// The supplied spec replaces any prior entry wholesale; partial updates
// require reading the existing spec first.
func RegisterModel(model string, spec ModelSpec) {
	modelRegistry[model] = spec
}

// ApplyModelOverrides parses and applies the MODEL_OVERRIDES env-var
// format. Each entry overrides (or adds) one model. Existing flags are
// preserved unless mentioned in the override — set `flag=false` to
// clear, omit to keep the registry's value.
//
// Format: `MODEL[:flag=value]*` entries joined by `;`. Whitespace OK.
//
//	GW_DUO:name=Cam Pan Duo,is_webrtc=true,is_pan=true
//	GW_NEW:name=Made-up Cam,is_gwell=true,is_gwell_p2p=true
//
// Flag names (case-insensitive): name, is_gwell, is_gwell_p2p,
// is_webrtc, is_pan, port_sweep, no_webrtc, gwell_lenses,
// stacked_lenses, is_lake, lake_resolution, lake_codec, lake_sealed,
// lake_wakeup, is_battery, is_doorbell. Returns a slice of (model, err) for entries
// that failed to parse so the caller can log them; the successful
// entries are applied regardless.
func ApplyModelOverrides(raw string) []ModelOverrideError {
	var errs []ModelOverrideError
	for entry := range strings.SplitSeq(raw, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		head, tail, _ := strings.Cut(entry, ":")
		model := strings.TrimSpace(head)
		if model == "" {
			errs = append(errs, ModelOverrideError{Entry: entry, Err: fmt.Errorf("empty model code")})
			continue
		}
		spec := ModelSpecFor(model) // start from the existing or default row
		entryErr := false
		for kv := range strings.SplitSeq(tail, ",") {
			kv = strings.TrimSpace(kv)
			if kv == "" {
				continue
			}
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				errs = append(errs, ModelOverrideError{Entry: entry, Err: fmt.Errorf("flag %q missing '='", kv)})
				entryErr = true
				continue
			}
			k = strings.ToLower(strings.TrimSpace(k))
			v = strings.TrimSpace(v)
			switch k {
			case "name":
				spec.Name = v
			case "is_gwell":
				spec.IsGwell = parseBoolFlag(v)
			case "is_gwell_p2p":
				spec.IsGwellP2P = parseBoolFlag(v)
			case "is_webrtc", "is_webrtc_streamer":
				spec.IsWebRTCStreamer = parseBoolFlag(v)
			case "is_pan":
				spec.IsPan = parseBoolFlag(v)
			case "is_doorbell":
				spec.Doorbell = parseBoolFlag(v)
			case "port_sweep":
				spec.PortSweep = parseBoolFlag(v)
			case "no_webrtc":
				spec.NoWebRTC = parseBoolFlag(v)
			case "is_lake":
				spec.IsLake = parseBoolFlag(v)
			case "lake_resolution":
				spec.LakeResolution = v
			case "lake_codec":
				spec.LakeCodec = strings.ToLower(v)
				if spec.LakeCodec != "h264" && spec.LakeCodec != "h265" {
					errs = append(errs, ModelOverrideError{Entry: entry, Err: fmt.Errorf("lake_codec %q is not h264 or h265", v)})
					entryErr = true
				}
			case "lake_sealed":
				spec.LakeSealed = parseBoolFlag(v)
			case "lake_wakeup":
				spec.LakeWakeup = parseBoolFlag(v)
			case "is_battery":
				spec.Battery = parseBoolFlag(v)
			case "gwell_lenses":
				n, err := strconv.Atoi(v)
				if err != nil || n < 0 || n > 2 {
					errs = append(errs, ModelOverrideError{Entry: entry, Err: fmt.Errorf("gwell_lenses %q is not 0, 1 or 2", v)})
					entryErr = true
				}
				spec.GwellLenses = n
			case "stacked_lenses":
				if v != "0" && v != "2" {
					errs = append(errs, ModelOverrideError{Entry: entry, Err: fmt.Errorf("stacked_lenses %q is not 0 or 2", v)})
					entryErr = true
				}
				spec.StackedLenses, _ = strconv.Atoi(v)
			default:
				errs = append(errs, ModelOverrideError{Entry: entry, Err: fmt.Errorf("unknown flag %q", k)})
				entryErr = true
			}
		}
		if !entryErr {
			RegisterModel(model, spec)
		}
	}
	return errs
}

// ModelOverrideError pairs the offending raw entry with its parse error
// so callers can log them user-actionably.
type ModelOverrideError struct {
	Entry string
	Err   error
}

func parseBoolFlag(v string) bool {
	switch strings.ToLower(v) {
	case "true", "yes", "1", "on":
		return true
	default:
		return false
	}
}

// CameraInfo holds discovered camera information from the Wyze API.
type CameraInfo struct {
	Name     string `json:"name"`
	Nickname string `json:"nickname"`
	Model    string `json:"model"`
	MAC      string `json:"mac"`
	LanIP    string `json:"lan_ip"`
	// LanIPFixed: LanIP is the operator's, from GWELL_LAN_IPS.
	LanIPFixed  bool   `json:"lan_ip_fixed,omitempty"`
	P2PID       string `json:"p2p_id"`
	ENR         string `json:"enr"`
	ParentENR   string `json:"parent_enr,omitempty"`
	ParentMAC   string `json:"parent_mac,omitempty"`
	DTLS        bool   `json:"dtls"`
	ParentDTLS  bool   `json:"parent_dtls"`
	FWVersion   string `json:"fw_version"`
	Online      bool   `json:"online"`
	ProductType string `json:"product_type"`
	Thumbnail   string `json:"thumbnail,omitempty"`
	// Power is the Wyze cloud power_switch: "on", "off", or "" when the
	// device list does not say.
	Power string `json:"power,omitempty"`
	// Dongle is device_params.dongle_product_model, the accessory on the
	// camera: HL_CFL floodlight, HL_CAM3SS lamp socket, HL_CGDC garage
	// door controller. "" is none.
	Dongle string `json:"dongle,omitempty"`
	// SignalStrength and RSSI are device_params.signal_strength and
	// rssi, the Wi-Fi signal the camera last reported to the cloud. nil
	// is not reported. RSSI is in dBm; the unit of SignalStrength is not
	// known.
	SignalStrength *int `json:"signal_strength,omitempty"`
	RSSI           *int `json:"rssi,omitempty"`
	// Battery is device_params.electricity, the battery level in
	// percent, for a camera with HasBattery.
	Battery *int `json:"battery,omitempty"`
	// Charging, SDCard and SDCardUsed (percent) are from HardwareState. nil
	// and "" are not reported.
	Charging   *bool  `json:"charging,omitempty"`
	SDCard     string `json:"sd_card,omitempty"`
	SDCardUsed *int   `json:"sd_card_used,omitempty"`
}

// HasGarageDongle says whether the camera has the garage door
// controller, which takes P1056 for the door, not a light.
func (c CameraInfo) HasGarageDongle() bool {
	return c.Dongle == "HL_CGDC"
}

// HasLight says whether the camera has a light the spotlight command
// switches: its own light, or a light accessory.
func (c CameraInfo) HasLight() bool {
	if c.HasLocalLight() || c.HasCloudLight() {
		return true
	}
	return c.hasLightAccessory()
}

// hasLightAccessory says whether a light accessory is on the camera.
func (c CameraInfo) hasLightAccessory() bool {
	return c.Dongle != "" && !c.HasGarageDongle()
}

// HasFloodlightKit says whether the camera is a V3 with the floodlight
// accessory, whose brightness go2rtc sets.
func (c CameraInfo) HasFloodlightKit() bool {
	return c.Model == "WYZE_CAKP2JFUS" && c.Dongle == "HL_CFL"
}

// LightPID is the cloud property that shows the light: P1056 for a light
// accessory, which goes before the camera's own light. "" is none: the
// garage door controller has P1056.
func (c CameraInfo) LightPID() string {
	if pid := ModelSpecFor(c.Model).LightPID; pid != "" && !c.hasLightAccessory() {
		return pid
	}
	if c.HasGarageDongle() {
		return ""
	}
	return "P1056"
}

// ReportsMotionLight says whether the cloud state follows a built-in light
// that motion turns on for some seconds.
func (c CameraInfo) ReportsMotionLight() bool {
	return c.HasCloudLight() || ModelSpecFor(c.Model).LightPID != "" && !c.hasLightAccessory()
}

// AccessoryBesideLight says whether the camera has a light accessory and a
// local light of its own. The spotlight command is then for the accessory,
// through the cloud: go2rtc would switch the camera's own light.
func (c CameraInfo) AccessoryBesideLight() bool {
	return ModelSpecFor(c.Model).LocalLight && c.hasLightAccessory()
}

// MayHaveLight is false when the camera certainly has no light. The Cam v3
// is true: it is not known if the camera reports a Spotlight Kit.
func (c CameraInfo) MayHaveLight() bool {
	return c.HasLight() || !c.HasGarageDongle() && !ModelSpecFor(c.Model).NoLight
}

// HasLakeSiren says whether the live Lake session of the camera switches
// its siren.
func (c CameraInfo) HasLakeSiren() bool {
	from := ModelSpecFor(c.Model).LakeSiren
	return from != "" && c.firmwareFrom(from)
}

// LakeLight is the property that switches the light on the live Lake
// session of the camera. "" is none.
func (c CameraInfo) LakeLight() string {
	spec := ModelSpecFor(c.Model)
	if !c.firmwareFrom(spec.LakeLightFrom) {
		return ""
	}
	return spec.LakeLight
}

// firmwareFrom says whether the firmware is version or newer. A firmware
// that is not known is older than each version but "" and "0".
func (c CameraInfo) firmwareFrom(version string) bool {
	have, want := versionParts(c.FWVersion), versionParts(version)
	for len(want) > 0 && want[len(want)-1] == 0 {
		want = want[:len(want)-1]
	}
	return slices.Compare(have, want) >= 0
}

// versionParts splits a version such as 4.70.0.920 into numbers, up to the
// first part that is not a number.
func versionParts(version string) []int {
	var parts []int
	for s := range strings.SplitSeq(version, ".") {
		n, err := strconv.Atoi(s)
		if err != nil {
			break
		}
		parts = append(parts, n)
	}
	return parts
}

// HasBattery says whether the camera can run on a battery, so its battery
// level means something.
func (c CameraInfo) HasBattery() bool {
	return ModelSpecFor(c.Model).Battery
}

// IsDoorbell says whether the camera has a doorbell button.
func (c CameraInfo) IsDoorbell() bool {
	return ModelSpecFor(c.Model).Doorbell
}

// ModelName returns the human-friendly model name, falling back to
// the raw model code when the model isn't in the registry yet.
// LanMAC is the MAC of the device that answers at LanIP: the base
// station for a camera that streams through one, else the camera.
func (c CameraInfo) LanMAC() string {
	if c.ParentMAC != "" {
		return c.ParentMAC
	}
	return c.MAC
}

func (c CameraInfo) ModelName() string {
	if spec := ModelSpecFor(c.Model); spec.Name != "" {
		return spec.Name
	}
	return c.Model
}

// IsGwell returns true if this camera uses the Gwell control plane.
func (c CameraInfo) IsGwell() bool {
	spec := ModelSpecFor(c.Model)
	return spec.IsGwell && !spec.IsLake
}

// IsGwellP2P returns true for cameras that stream via gwell-proxy,
// also when the cloud reports an empty LAN IP.
func (c CameraInfo) IsGwellP2P() bool {
	spec := ModelSpecFor(c.Model)
	return spec.IsGwellP2P && !spec.IsLake
}

// IsWebRTCStreamer returns true when this camera streams via Wyze's
// WebRTC path (served by go2rtc's native #format=wyze source). True
// when the registry says so, or for a Gwell model without the Gwell P2P
// flag that the cloud reports without a LAN IP.
func (c CameraInfo) IsWebRTCStreamer() bool {
	spec := ModelSpecFor(c.Model)
	if spec.IsLake {
		return false
	}
	if spec.IsWebRTCStreamer {
		return true
	}
	if spec.IsGwell && !spec.IsGwellP2P && (c.LanIP == "" || c.LanIP == "0.0.0.0") {
		return true
	}
	return false
}

// IsLakeStreamer reports whether the camera streams over Lake (Agora RTC).
func (c CameraInfo) IsLakeStreamer() bool {
	return ModelSpecFor(c.Model).IsLake
}

// SendsHEVC says whether the video is H.265, which not all browsers play.
func (c CameraInfo) SendsHEVC() bool {
	return c.IsLakeStreamer() && ModelSpecFor(c.Model).LakeCodec != "h264"
}

// IsTutkStreamer reports whether the camera defaults to the TUTK path.
func (c CameraInfo) IsTutkStreamer() bool {
	return !(c.IsLakeStreamer() || c.IsWebRTCStreamer() || c.IsGwell())
}

// HasGwellSetting says whether gwell-proxy can write the setting on a
// camera with GwellLenses.
func (c CameraInfo) HasGwellSetting(name string) bool {
	if c.GwellLenses() == 0 {
		return false
	}
	doorbell := c.Model == "GW_BE1"
	switch name {
	case "night_vision", "time_watermark", "logo_watermark", "record_sound":
		return true
	case "wdr", "motion_level":
		return doorbell
	case "night_trigger", "irled", "status_light", "motion_tagging", "rotate", "motion_sensitivity":
		return !doorbell
	case "pan_cruise":
		return c.IsPanCam()
	case "quick_reply":
		// It goes over the video session.
		return !c.IsWebRTCStreamer() && len(c.QuickReplies()) > 0
	case "motion_tracking", "pan_speed":
		return c.Model == "GW_PANOG"
	}
	return false
}

// GwellLenses is the lens count of the camera's Gwell night view
// setting; 0 when the bridge sends it no settings over Gwell.
func (c CameraInfo) GwellLenses() int {
	return ModelSpecFor(c.Model).GwellLenses
}

// StackedLenses is the number of lens pictures in the camera's Gwell
// picture, from top to bottom; 0 when it is one picture.
func (c CameraInfo) StackedLenses() int {
	return ModelSpecFor(c.Model).StackedLenses
}

// LensCurve is the correction of the wide lens; zero is none.
func (c CameraInfo) LensCurve() [2]float64 {
	return ModelSpecFor(c.Model).LensCurve
}

// LensHeights is the ratio of the heights of the two stacked pictures.
func (c CameraInfo) LensHeights() [2]int {
	return ModelSpecFor(c.Model).lensHeights()
}

func (s ModelSpec) lensHeights() [2]int {
	if s.LensHeights[0] <= 0 || s.LensHeights[1] <= 0 {
		return [2]int{1, 1}
	}
	return s.LensHeights
}

// AllLensHeights lists each LensHeights of the registry once. {1, 1} is
// always in it, for a model that MODEL_OVERRIDES adds.
func AllLensHeights() [][2]int {
	all := [][2]int{{1, 1}}
	for _, spec := range modelRegistry {
		if h := spec.lensHeights(); !slices.Contains(all, h) {
			all = append(all, h)
		}
	}
	return all
}

// IsPanCam returns true if this is a pan/tilt camera.
func (c CameraInfo) IsPanCam() bool {
	return ModelSpecFor(c.Model).IsPan
}

// HasFixedResolution reports whether the camera streams one resolution
// only, so it has no SD substream.
func (c CameraInfo) HasFixedResolution() bool {
	return ModelSpecFor(c.Model).FixedResolution
}

// HasLocalLight reports whether the camera's light is switched over
// TUTK only.
func (c CameraInfo) HasLocalLight() bool {
	return ModelSpecFor(c.Model).LocalLight && !c.hasLightAccessory()
}

// HDProfile is the WebRTC profile asked for at quality hd when no
// WEBRTC_PROFILE is set, or "".
func (c CameraInfo) HDProfile() string {
	return ModelSpecFor(c.Model).HDProfile
}

// HasPortSweep reports whether go2rtc sweeps for the camera's port when
// it does not answer discovery on UDP 32761.
func (c CameraInfo) HasPortSweep() bool {
	return ModelSpecFor(c.Model).PortSweep
}

// HasWebRTCRoute reports whether Wyze can serve the camera over WebRTC,
// so a failure streak on its own route can promote it.
func (c CameraInfo) HasWebRTCRoute() bool {
	return !ModelSpecFor(c.Model).NoWebRTC
}

var nameCleanRE = regexp.MustCompile(`[^\w\-]+`)

// NormalizedName returns a URL-safe lowercase name with spaces replaced.
func (c CameraInfo) NormalizedName() string {
	name := c.Nickname
	if name == "" {
		name = c.MAC
	}
	name = strings.ReplaceAll(strings.TrimSpace(name), " ", "_")
	name = nameCleanRE.ReplaceAllString(name, "")
	return strings.ToLower(name)
}

// StreamURL generates a go2rtc wyze:// stream URL for this camera.
func (c CameraInfo) StreamURL(quality string) string {
	u := fmt.Sprintf(
		"wyze://%s?uid=%s&enr=%s&mac=%s&model=%s&subtype=%s&dtls=%v",
		c.LanIP,
		c.P2PID,
		url.QueryEscape(c.ENR),
		c.MAC,
		c.Model,
		quality,
		c.DTLS,
	)
	if c.ParentMAC != "" {
		u += "&parent_mac=" + c.ParentMAC + "&parent_enr=" + url.QueryEscape(c.ParentENR)
	}
	if c.HasPortSweep() {
		u += "&sweep=true"
	}
	if c.HasRemote() {
		u += "&remote=true"
	}
	if VerboseStreams {
		u += "&verbose=true"
	}
	return u
}

// HasRemote says whether go2rtc can find the camera on another network
// over TUTK. go2rtc does this for DTLS cameras only.
func (c CameraInfo) HasRemote() bool { return TUTKRemote.Load() && c.DTLS }

// TUTKRemote adds remote=true to the wyze:// URL of each DTLS camera, so
// go2rtc asks the TUTK servers for a camera that the LAN does not find.
// Set once at startup from TUTK_REMOTE.
var TUTKRemote atomic.Bool

// VerboseStreams adds verbose=true to each wyze:// URL, so go2rtc logs the
// Wyze handshake. Set once at startup from FORCE_IOTC_DETAIL.
var VerboseStreams bool
