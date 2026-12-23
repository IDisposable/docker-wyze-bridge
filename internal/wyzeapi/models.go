package wyzeapi

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// ModelSpec is the routing + UI metadata for a single Wyze product
// code. New camera = one row in modelRegistry + a README table row.
type ModelSpec struct {
	Name string
	// IsGwell: uses Wyze's Gwell/IoTVideo control plane. Doorbell-
	// lineage Gwell models also set IsWebRTCStreamer; OG models don't.
	IsGwell bool
	// IsGwellP2P: OG-family Gwell models that always stream via
	// gwell-proxy on the LAN, even when the Wyze cloud reports an
	// empty LAN IP. Pinned so they don't fall into the WebRTC
	// fallback path that's meant for doorbell-lineage models.
	IsGwellP2P bool
	// IsWebRTCStreamer: streams via Wyze's mars-webcsrv KVS signaling
	// (go2rtc's native #format=wyze source).
	IsWebRTCStreamer bool
	IsPan            bool
	IsDoorbell       bool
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
	// PortSweep: the camera does not answer discovery on UDP 32761, so
	// go2rtc sweeps for its port (sweep=true).
	PortSweep bool
	// HDProfile: the WebRTC profile go2rtc asks for at quality hd when
	// WEBRTC_PROFILE is not set.
	HDProfile string
	// NoWebRTC: Wyze has no WebRTC (KVS) route for the model, so TUTK
	// failures do not promote it to WebRTC.
	NoWebRTC bool
	// GwellLenses: the lens count of the camera's Gwell night view
	// setting, which gwell-proxy writes over a Gwell control session.
	// 0 is no Gwell settings.
	GwellLenses int
	// IsLake: streams over Agora RTC, which Wyze calls Lake. It has
	// priority over the other path flags.
	IsLake bool
	// LakeResolution: the camera::resolution value of the camera's top
	// resolution. "" is 2k.
	LakeResolution string
	// LakeSealed: the camera ignores data stream commands that are not
	// encrypted.
	LakeSealed bool
	// LakeWakeup: the cloud must wake the camera before it joins the
	// channel.
	LakeWakeup bool
	// Battery: the camera can run on a battery and reports its level.
	Battery bool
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
	"HL_PAN3":        {Name: "Pan V3", IsPan: true, NoLight: true},
	"HL_PANP":        {Name: "Pan Pro", IsPan: true},
	// Lake cameras: 2k gives 3840x2160 on HL_PAN4. HL_BCP stays at
	// 640x360 with 2k; 2.5k gives 2560x1440.
	"HL_PAN4": {Name: "Pan v4", IsLake: true, IsPan: true},
	"HL_BCP":  {Name: "Bulb Cam Pan", IsLake: true, IsPan: true, LakeResolution: "2.5k", LakeSealed: true},
	"ME_WCO3": {Name: "Solar Cam Pan", IsLake: true, IsPan: true, LakeWakeup: true, Battery: true},
	"HL_CFL2": {Name: "Floodlight V2", LocalLight: true, PortSweep: true},
	// Bulb Cam: TUTK discovery times out (IOTC_ER_TIMEOUT) and
	// get_streams returns a mars-webcsrv URL. It sends 640x360 until a
	// viewer asks for a higher profile; 2k gives 2304x1296.
	"HL_BC":   {Name: "Bulb Cam", IsWebRTCStreamer: true, LocalLight: true, HDProfile: "2k"},
	"WYZEDB3": {Name: "Doorbell", IsDoorbell: true},
	"HL_DB2":  {Name: "Doorbell V2", IsDoorbell: true},
	"GW_BE1":  {Name: "Doorbell Pro", IsGwell: true, IsWebRTCStreamer: true, IsDoorbell: true, Battery: true},
	"AN_RDB1": {Name: "Doorbell Pro 2", IsGwell: true, IsWebRTCStreamer: true, IsDoorbell: true},
	"GW_DBD":  {Name: "Doorbell Duo", IsGwell: true, IsWebRTCStreamer: true, IsDoorbell: true, Battery: true},
	// OG (FW 1.1.0.123) streams over gwell-proxy LAN-direct. It does
	// not answer a mars-webcsrv WebRTC offer, and the cloud relay
	// drops the session. OG 3X is not tested on either path.
	"GW_GC1": {Name: "OG", IsGwell: true, IsGwellP2P: true, GwellLenses: 1},
	"GW_GC2": {Name: "OG 3X", IsWebRTCStreamer: true},
	"GW_WC":  {Name: "Window Cam", IsGwell: true, IsGwellP2P: true},
	// GW_DUO: PR #118 hardware-verified WebRTC via mars-webcsrv (same as
	// GW_BE1 Doorbell Pro). PR #116 had it as Gwell P2P; PR #118 wins
	// because get_streams returns a wyze-mars-webcsrv signaling URL.
	"GW_DUO":  {Name: "Cam Pan Duo", IsWebRTCStreamer: true, IsPan: true, GwellLenses: 2},
	"WVOD1":   {Name: "Outdoor", Battery: true},
	"HL_WCO2": {Name: "Outdoor V2", Battery: true},
	"AN_RSCW": {Name: "Battery Cam Pro", Battery: true},
	"LD_CFP":  {Name: "Floodlight Pro", IsWebRTCStreamer: true},
}

// ModelSpecFor returns the registry entry for a model code, or the
// zero spec if the model isn't registered.
func ModelSpecFor(model string) ModelSpec {
	return modelRegistry[model]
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
// is_webrtc, is_pan, is_doorbell, port_sweep, no_webrtc, gwell_lenses,
// is_lake, lake_resolution, lake_sealed, lake_wakeup, is_battery.
// Returns a slice of (model, err)
// for entries that failed to parse so the caller can log them; the
// successful entries are applied regardless.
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
		spec := modelRegistry[model] // start from existing or zero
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
				spec.IsDoorbell = parseBoolFlag(v)
			case "port_sweep":
				spec.PortSweep = parseBoolFlag(v)
			case "no_webrtc":
				spec.NoWebRTC = parseBoolFlag(v)
			case "is_lake":
				spec.IsLake = parseBoolFlag(v)
			case "lake_resolution":
				spec.LakeResolution = v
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
	Name        string `json:"name"`
	Nickname    string `json:"nickname"`
	Model       string `json:"model"`
	MAC         string `json:"mac"`
	LanIP       string `json:"lan_ip"`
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

// LightPID is the cloud property that shows the light: P1056 for a light
// accessory, which goes before the camera's own light. "" is none: the
// garage door controller has P1056.
func (c CameraInfo) LightPID() string {
	if pid := modelRegistry[c.Model].LightPID; pid != "" && !c.hasLightAccessory() {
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
	return c.HasCloudLight() || modelRegistry[c.Model].LightPID != "" && !c.hasLightAccessory()
}

// AccessoryBesideLight says whether the camera has a light accessory and a
// local light of its own. The spotlight command is then for the accessory,
// through the cloud: go2rtc would switch the camera's own light.
func (c CameraInfo) AccessoryBesideLight() bool {
	return modelRegistry[c.Model].LocalLight && c.hasLightAccessory()
}

// MayHaveLight is false when the camera certainly has no light. The Cam v3
// is true: it is not known if the camera reports a Spotlight Kit.
func (c CameraInfo) MayHaveLight() bool {
	return c.HasLight() || !c.HasGarageDongle() && !modelRegistry[c.Model].NoLight
}

// HasBattery says whether the camera can run on a battery, so its battery
// level means something.
func (c CameraInfo) HasBattery() bool {
	return modelRegistry[c.Model].Battery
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
	if spec, ok := modelRegistry[c.Model]; ok {
		return spec.Name
	}
	return c.Model
}

// IsGwell returns true if this camera uses the Gwell control plane
// (gwell-proxy LAN-direct for OG models; WebRTC for doorbell lineage).
func (c CameraInfo) IsGwell() bool {
	spec := modelRegistry[c.Model]
	return spec.IsGwell && !spec.IsLake
}

// IsGwellP2P returns true for OG-family cameras that always stream
// via gwell-proxy, even when the cloud reports an empty LAN IP.
func (c CameraInfo) IsGwellP2P() bool {
	spec := modelRegistry[c.Model]
	return spec.IsGwellP2P && !spec.IsLake
}

// IsWebRTCStreamer returns true when this camera streams via Wyze's
// WebRTC path (served by go2rtc's native #format=wyze source). True
// either because the model is explicitly flagged in the registry,
// or because it's a non-OG Gwell model the cloud reports without a
// LAN IP (a reliable runtime signal for the doorbell lineage). OG
// models are excluded — gwell-proxy discovers their LAN IP over P2P.
func (c CameraInfo) IsWebRTCStreamer() bool {
	spec := modelRegistry[c.Model]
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
	return modelRegistry[c.Model].IsLake
}

// IsTutkStreamer reports whether the camera defaults to the TUTK path.
func (c CameraInfo) IsTutkStreamer() bool {
	return !(c.IsLakeStreamer() || c.IsWebRTCStreamer() || c.IsGwell())
}

// GwellLenses is the lens count of the camera's Gwell night view
// setting; 0 when the bridge sends it no settings over Gwell.
func (c CameraInfo) GwellLenses() int {
	return modelRegistry[c.Model].GwellLenses
}

// IsPanCam returns true if this is a pan/tilt camera.
func (c CameraInfo) IsPanCam() bool {
	return modelRegistry[c.Model].IsPan
}

// HasFixedResolution reports whether the camera streams one resolution
// only, so it has no SD substream.
func (c CameraInfo) HasFixedResolution() bool {
	return modelRegistry[c.Model].FixedResolution
}

// HasLocalLight reports whether the camera's light is switched over
// TUTK only.
func (c CameraInfo) HasLocalLight() bool {
	return modelRegistry[c.Model].LocalLight && !c.hasLightAccessory()
}

// HDProfile is the WebRTC profile asked for at quality hd when no
// WEBRTC_PROFILE is set, or "".
func (c CameraInfo) HDProfile() string {
	return modelRegistry[c.Model].HDProfile
}

// HasPortSweep reports whether go2rtc sweeps for the camera's port when
// it does not answer discovery on UDP 32761.
func (c CameraInfo) HasPortSweep() bool {
	return modelRegistry[c.Model].PortSweep
}

// HasWebRTCRoute reports whether Wyze can serve the camera over WebRTC,
// so a TUTK failure streak can promote it.
func (c CameraInfo) HasWebRTCRoute() bool {
	return !modelRegistry[c.Model].NoWebRTC
}

// IsDoorbell returns true if this is a doorbell camera.
func (c CameraInfo) IsDoorbell() bool {
	return modelRegistry[c.Model].IsDoorbell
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
	if VerboseStreams {
		u += "&verbose=true"
	}
	return u
}

// VerboseStreams adds verbose=true to each wyze:// URL, so go2rtc logs the
// Wyze handshake. Set once at startup from FORCE_IOTC_DETAIL.
var VerboseStreams bool
