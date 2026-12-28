// Package config loads and validates all bridge configuration from
// environment variables, Docker secrets, and optional YAML config files.
package config

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// Config holds the canonical, validated configuration for the bridge.
type Config struct {
	// Wyze account credentials
	WyzeEmail    string
	WyzePassword string
	WyzeAPIID    string
	WyzeAPIKey   string
	WyzeTOTPKey  string

	// Bridge HTTP server (WebUI + REST API)
	BridgeIP       string // host IP used in WebRTC ICE candidates and URL generation
	BridgePort     int
	BridgeAuth     bool
	BridgeUsername string
	BridgePassword string
	BridgeAPIToken string // bearer token for REST API
	STUNServer     string
	HAAddon        bool // runs as a Home Assistant add-on (SUPERVISOR_TOKEN is set)
	// HAStreamCameras makes a Generic Camera entry in HA for each
	// camera, with its RTSP stream. Add-on only.
	HAStreamCameras bool

	// Stream Auth — go2rtc RTSP/WebRTC consumer credentials
	StreamAuth string

	// External go2rtc. When non-empty the bridge uses this as its
	// go2rtc instead of spawning one — e.g. a shared go2rtc already
	// running for Frigate. Format: "http://host:1984". In this mode
	// the bridge does NOT write go2rtc.yaml and does NOT configure
	// recording; the user manages that upstream.
	Go2RTCURL string

	// go2rtc listener + auth knobs. Only meaningful when we're
	// spawning the sidecar (Go2RTCURL empty). Zero-valued ports fall
	// back to go2rtc's historical defaults (API 1984, RTSP 8554,
	// WebRTC HTTP 8889). Empty auth = unauthenticated. Motivated by
	// issues #123 (auth on 1984) and #108 (Frigate port collision).
	Go2RTCAPIPort      int
	Go2RTCAPIUsername  string
	Go2RTCAPIPassword  string
	Go2RTCRTSPPort     int
	Go2RTCWebRTCPort   int
	Go2RTCExtraStreams string // GO2RTC_EXTRA_STREAMS="name=src,name=src"
	Go2RTCExtraYAML    string // GO2RTC_EXTRA_YAML="…"; appended verbatim

	// MQTT
	MQTTEnabled        bool
	MQTTHost           string
	MQTTPort           int
	MQTTUsername       string
	MQTTPassword       string
	MQTTTopic          string
	MQTTDiscoveryTopic string // HA discovery prefix

	// Camera Filtering
	FilterNames  []string
	FilterModels []string
	FilterMACs   []string
	FilterBlocks bool

	// Camera Defaults
	Quality string
	Audio   bool
	// SirenEnabled gates MQTT set/alarm. The siren is loud and also
	// flashes the status LED. Default off.
	SirenEnabled bool
	// GarageEnabled lets the WebUI, REST and MQTT move the garage door of a
	// camera with the garage door controller. Default off.
	GarageEnabled bool

	// TUTKFallbackThreshold is the consecutive-TUTK-failure count at
	// which a camera is auto-promoted to the WebRTC path. Motivated
	// by Wyze's 2025-02 firmware disabling TUTK on newer HL_CAM4
	// units. Zero disables the auto-fallback (operators fall back to
	// the manual MODEL_OVERRIDES workaround). See
	// DOCS/TUTK_WEBRTC_FALLBACK_DESIGN.md.
	TUTKFallbackThreshold int

	// LanIPResolve checks where each TUTK camera actually is on the
	// LAN (by MAC, via ARP) before go2rtc dials it, because the Wyze
	// cloud's idea of a camera's IP can lag a DHCP change by hours.
	// LanIPSweep allows the last-resort subnet sweep when nothing
	// cheaper finds a camera that moved. LanIPRecheck is how often
	// streaming cameras are re-verified so a mid-run address change is
	// caught without a restart; zero disables. See internal/lanresolve.
	LanIPResolve bool
	LanIPSweep   bool
	LanIPRecheck time.Duration

	// TUTKRemote lets go2rtc ask the TUTK servers for a camera that the
	// LAN does not find, and connect to it over the internet.
	TUTKRemote bool

	// Recording
	RecordAll      bool
	RecordPath     string
	RecordFileName string
	RecordLength   time.Duration
	RecordKeep     time.Duration
	// RecordCmd overrides the default ffmpeg recording argv. Empty =
	// use the built-in default. See recording/template.go for the
	// supported token list. Per-camera overrides via RECORD_CMD_<CAM>
	// land on CamOverride.RecordCmd.
	RecordCmd string

	// Snapshots — SnapshotPath is the directory template (strftime +
	// {cam_name} subdirs OK); SnapshotFileName is the filename stem
	// template (.jpg auto-appended). Both accept the same tokens.
	SnapshotPath     string
	SnapshotFileName string
	SnapshotInterval int
	SnapshotKeep     time.Duration
	SnapshotCameras  []string

	// Alerts — mirror of Wyze cloud motion/sound events (snapshots + clips).
	AlertsInterval time.Duration // 0 disables
	AlertsPath     string
	AlertsKeep     time.Duration
	AlertsLookBack time.Duration // re-read window for late tags and clips; 0 disables

	// Sunrise/Sunset
	Latitude  float64
	Longitude float64

	// Paths
	StateDir string

	// Webhooks
	WebhookURLs string // comma-separated URLs

	// Debugging
	LogLevel        zerolog.Level
	ForceIOTCDetail bool

	// Gwell (IoTVideo) P2P proxy for GW_* cameras.
	GwellEnabled        bool
	GwellBinary         string
	GwellPort           int    // gwell-proxy HTTP port on loopback; go2rtc pulls /stream/<MAC> from it
	GwellDumpDir        string // if non-empty, gwell-proxy tees raw H.264 to this dir for offline ffprobe
	GwellDeadmanTimeout time.Duration
	GwellStallTimeout   time.Duration // gwell-proxy -stall-timeout (0 = off)
	GwellReconnectDelay time.Duration // gwell-proxy -reconnect-delay (0 = proxy default)
	GwellLinger         time.Duration // gwell-proxy -linger: P2P session time after the last reader
	// StreamLinger is how long go2rtc keeps the session of a TUTK or
	// WebRTC camera after the last viewer, LakeLinger that of a Lake
	// camera. 0 ends it at once.
	StreamLinger time.Duration
	LakeLinger   time.Duration
	// ModelOverrides is the raw MODEL_OVERRIDES string applied to the
	// wyzeapi model registry at startup. See wyzeapi.ApplyModelOverrides.
	ModelOverrides string

	// WebRTCProfile is the profile go2rtc asks a WebRTC camera for over
	// the KVS data channel, for example "2k". Empty or "none" asks for
	// nothing.
	WebRTCProfile string

	// SubstreamWidth > 0 adds a <cam>_sub stream per camera that go2rtc
	// transcodes to this width on demand. 0 is off.
	SubstreamWidth int
	// SubstreamCodec "h264" adds a <cam>_sub stream per camera with no
	// SubstreamWidth: an H.264 transcode in the size of the main stream.
	// Another value is off.
	SubstreamCodec string
	// Substream adds a <cam>_sub stream to each TUTK or WebRTC camera
	// with no SubstreamWidth or SubstreamCodec: the SD channel, or a copy
	// of the WebRTC stream.
	Substream bool
	// noSubstreamPresets is set by DisableSubstreams: go2rtc has no
	// substream presets, so a WebRTC substream is always a copy.
	noSubstreamPresets bool

	// SplitLenses adds a <cam>_lens<N> stream for each lens of a camera
	// that sends the pictures of its lenses in one picture.
	SplitLenses bool

	// ONVIF server: one device per camera, all on ONVIFPort under
	// /onvif/<cam_name>/. ONVIFUsername empty means the stream or
	// bridge user (cmd/wyze-bridge/onvif.go).
	ONVIFEnabled bool
	ONVIFPort    int
	// ONVIFCameraPorts gives each device a port of its own above ONVIFPort.
	ONVIFCameraPorts bool
	ONVIFDiscovery   bool
	ONVIFUsername    string
	ONVIFPassword    string

	// Per-camera overrides keyed by normalized camera name (UPPER_CASE)
	CamOverrides map[string]CamOverride

	// saved are the options from the camera pages, with the same keys; see
	// saved.go.
	savedMu sync.RWMutex
	saved   map[string]CamOverride

	// Refresh interval for Wyze API camera list
	RefreshInterval time.Duration
}

// CamOverride holds per-camera setting overrides.
type CamOverride struct {
	Quality        *string
	Audio          *bool
	Record         *bool
	RecordCmd      *string // per-camera RECORD_CMD_<CAM> — overrides global
	WebRTCProfile  *string // per-camera WEBRTC_PROFILE_<CAM>
	RTSPURL        *string // per-camera RTSP_URL_<CAM>: the camera's own RTSP server
	ONVIFPort      *int    // per-camera ONVIF_PORT_<CAM>: a port of its own
	SubstreamWidth *int    // per-camera SUBSTREAM_WIDTH_<CAM>; 0 is off
	SubstreamCodec *string // per-camera SUBSTREAM_CODEC_<CAM>; "none" is off
	Substream      *bool   // per-camera SUBSTREAM_<CAM>
	SplitLenses    *bool   // per-camera SPLIT_LENSES_<CAM>
	AutoWake       *bool   // per-camera AUTO_WAKE_<CAM>
	Snapshot       *bool   // saved on the camera's page only; see SNAPSHOT_CAMERAS
	PTZInvert      string  // per-camera PTZ_INVERT_<CAM>; "" is the rule of the model
}

// Load reads configuration from environment variables, Docker secrets,
// and an optional YAML config file, returning a validated Config.
//
// Env var naming was reorganized in 4.0 — see MIGRATION.md for the
// full rename table. No aliases are kept; 3.x configs must be updated.
func Load() (*Config, error) {
	cfg := &Config{
		// Wyze account credentials
		WyzeEmail:    secret("WYZE_EMAIL"),
		WyzePassword: secret("WYZE_PASSWORD"),
		WyzeAPIID:    secretWithAlias("WYZE_API_ID", "API_ID"),
		WyzeAPIKey:   secretWithAlias("WYZE_API_KEY", "API_KEY"),
		WyzeTOTPKey:  env("WYZE_TOTP_KEY", ""),

		// Bridge HTTP server
		BridgeIP:       env("BRIDGE_IP", ""),
		BridgePort:     envInt("BRIDGE_PORT", 5080),
		BridgeAuth:     envBool("BRIDGE_AUTH", false),
		BridgeUsername: env("BRIDGE_USERNAME", "wyze"),
		BridgePassword: env("BRIDGE_PASSWORD", ""),
		BridgeAPIToken: env("BRIDGE_API_TOKEN", ""),
		STUNServer:     env("STUN_SERVER", "stun:stun.l.google.com:19302"),
		HAAddon:        os.Getenv("SUPERVISOR_TOKEN") != "",

		HAStreamCameras: envBool("HA_STREAM_CAMERAS", false),

		// Stream Auth
		StreamAuth: env("STREAM_AUTH", ""),

		// External go2rtc (empty = spawn our own)
		Go2RTCURL: env("GO2RTC_URL", ""),

		Go2RTCAPIPort:      envInt("GO2RTC_API_PORT", 1984),
		Go2RTCAPIUsername:  env("GO2RTC_API_USERNAME", ""),
		Go2RTCAPIPassword:  env("GO2RTC_API_PASSWORD", ""),
		Go2RTCRTSPPort:     envInt("GO2RTC_RTSP_PORT", 8554),
		Go2RTCWebRTCPort:   envInt("GO2RTC_WEBRTC_PORT", 8889),
		Go2RTCExtraStreams: env("GO2RTC_EXTRA_STREAMS", ""),
		Go2RTCExtraYAML:    env("GO2RTC_EXTRA_YAML", ""),

		// MQTT
		MQTTEnabled:        envBool("MQTT_ENABLED", false),
		MQTTHost:           env("MQTT_HOST", ""),
		MQTTPort:           envInt("MQTT_PORT", 1883),
		MQTTUsername:       secret("MQTT_USERNAME"),
		MQTTPassword:       secret("MQTT_PASSWORD"),
		MQTTTopic:          env("MQTT_TOPIC", "wyzebridge"),
		MQTTDiscoveryTopic: env("MQTT_DISCOVERY_TOPIC", "homeassistant"),

		// Camera Filtering
		FilterNames:  envList("FILTER_NAMES"),
		FilterModels: envList("FILTER_MODELS"),
		FilterMACs:   envList("FILTER_MACS"),
		FilterBlocks: envBool("FILTER_BLOCKS", false),

		// Camera Defaults
		Quality:               env("QUALITY", "hd"),
		Audio:                 envBool("AUDIO", true),
		SirenEnabled:          envBool("SIREN_ENABLED", false),
		GarageEnabled:         envBool("GARAGE_ENABLED", false),
		TUTKFallbackThreshold: envInt("TUTK_FALLBACK_THRESHOLD", 5),

		// LAN IP verification for TUTK cameras. Needs network_mode:
		// host (which TUTK needs anyway); harmless elsewhere — with
		// no usable engine the cloud IP is used as before.
		LanIPResolve: envBool("LAN_IP_RESOLVE", true),
		LanIPSweep:   envBool("LAN_IP_SWEEP", true),
		LanIPRecheck: envDuration("LAN_IP_RECHECK", 2*time.Minute),

		TUTKRemote: envBool("TUTK_REMOTE", true),

		// Recording — default under /media/recordings so bare-Docker
		// users can mount a single host directory at /media and get
		// both recordings and snapshots. HA addon scopes its shared
		// /media via run.sh to /media/wyze_bridge/ subdirs.
		RecordAll:      envBool("RECORD_ALL", false),
		RecordPath:     env("RECORD_PATH", "/media/recordings/{cam_name}/%Y/%m/%d"),
		RecordFileName: env("RECORD_FILE_NAME", "%H-%M-%S"),
		RecordLength:   envDuration("RECORD_LENGTH", 60*time.Second),
		RecordKeep:     envDuration("RECORD_KEEP", 0),
		RecordCmd:      env("RECORD_CMD", ""),

		// Snapshots — per-camera/ per-day layout under /media/snapshots.
		// One date directory because snapshots are JPEGs, not multi-gig
		// recordings, and nesting Y/m/d is overkill for the file volume.
		// Override SNAPSHOT_FILE_NAME to {cam_name} for the old
		// flat-overwrite shape (single "latest" JPEG per camera) —
		// useful for integrations that poll for the current frame.
		SnapshotPath:     env("SNAPSHOT_PATH", "/media/snapshots/{cam_name}/%Y-%m-%d"),
		SnapshotFileName: env("SNAPSHOT_FILE_NAME", "%H-%M-%S"),
		SnapshotInterval: envSeconds("SNAPSHOT_INTERVAL", 0),
		SnapshotKeep:     envDuration("SNAPSHOT_KEEP", 0),
		SnapshotCameras:  envList("SNAPSHOT_CAMERAS"),

		AlertsInterval: envDuration("ALERTS_INTERVAL", time.Minute),
		AlertsPath:     env("ALERTS_PATH", "/media/alerts"),
		AlertsKeep:     envDuration("ALERTS_KEEP", 7*24*time.Hour),
		AlertsLookBack: envDuration("ALERTS_LOOK_BACK", 10*time.Minute),

		// Sunrise/Sunset
		Latitude:  envFloat("LATITUDE", 0),
		Longitude: envFloat("LONGITUDE", 0),

		// Paths
		StateDir: env("STATE_DIR", "/config"),

		// Webhooks
		WebhookURLs: env("WEBHOOK_URLS", ""),

		// Debugging
		LogLevel:        parseLogLevel(env("LOG_LEVEL", "info")),
		ForceIOTCDetail: envBool("FORCE_IOTC_DETAIL", false),

		// Gwell (IoTVideo) P2P sidecar for the GW_ cameras except the
		// Doorbell Pro (GW_BE1); see internal/wyzeapi/models.go.
		// Default on: the sidecar starts with the bridge and is idle
		// until go2rtc asks it for a camera. GWELL_ENABLED=false does
		// not start the sidecar: a Gwell camera then uses WebRTC, or
		// is skipped when it has no WebRTC route.
		GwellEnabled:        envBool("GWELL_ENABLED", true),
		GwellBinary:         env("GWELL_BINARY", ""),
		GwellPort:           envInt("GWELL_PORT", DefaultGwellPort),
		GwellDumpDir:        env("GWELL_DUMP_DIR", ""),
		GwellDeadmanTimeout: envDuration("GWELL_DEADMAN_TIMEOUT", 30*time.Second),
		GwellStallTimeout:   envDuration("GWELL_STALL_TIMEOUT", 0),
		GwellReconnectDelay: envDuration("GWELL_RECONNECT_DELAY", 0),
		GwellLinger:         envDuration("GWELL_LINGER", 45*time.Second),
		StreamLinger:        envDuration("STREAM_LINGER", 30*time.Second),
		LakeLinger:          envDuration("LAKE_LINGER", 15*time.Second),
		ModelOverrides:      env("MODEL_OVERRIDES", ""),
		WebRTCProfile:       env("WEBRTC_PROFILE", ""),
		SubstreamWidth:      EvenWidth(envInt("SUBSTREAM_WIDTH", 0)),
		SubstreamCodec:      env("SUBSTREAM_CODEC", ""),
		Substream:           envBool("SUBSTREAM", false),
		SplitLenses:         envBool("SPLIT_LENSES", true),
		ONVIFEnabled:        envBool("ONVIF_ENABLED", false),
		ONVIFPort:           envInt("ONVIF_PORT", 8600),
		ONVIFCameraPorts:    envBool("ONVIF_CAMERA_PORTS", false),
		ONVIFDiscovery:      envBool("ONVIF_DISCOVERY", true),
		ONVIFUsername:       env("ONVIF_USERNAME", ""),
		ONVIFPassword:       env("ONVIF_PASSWORD", ""),

		// Internals
		CamOverrides:    make(map[string]CamOverride),
		RefreshInterval: envDuration("REFRESH_INTERVAL", 30*time.Minute),
	}

	// Derive default BRIDGE_PASSWORD from WYZE_EMAIL if not set
	if cfg.BridgePassword == "" && cfg.WyzeEmail != "" {
		parts := strings.SplitN(cfg.WyzeEmail, "@", 2)
		cfg.BridgePassword = parts[0]
	}

	// MQTT_HOST presence implies MQTT_ENABLED, unless MQTT_ENABLED was set
	// explicitly: the HA add-on fills MQTT_HOST from the Supervisor's MQTT
	// service, and an explicit MQTT_ENABLED=false must still turn MQTT off.
	if os.Getenv("MQTT_ENABLED") == "" && cfg.MQTTHost != "" {
		cfg.MQTTEnabled = true
	}

	// Load optional YAML config (for bare-Docker users who prefer
	// a config file to env vars; HA addon bashios options.json
	// into env vars before we get here).
	if err := cfg.loadYAML(); err != nil {
		// YAML is optional; log but don't fail
		fmt.Printf("warning: config.yml: %v\n", err)
	}

	// Load per-camera overrides from env
	cfg.loadCamOverrides()

	return cfg, nil
}

// CamQuality returns the effective quality for a camera.
func (c *Config) CamQuality(camName string) string {
	key := normalizeCamName(camName)
	if ov, ok := c.CamOverrides[key]; ok && ov.Quality != nil {
		return *ov.Quality
	}
	return c.Quality
}

// CamAudio returns the effective audio setting for a camera.
func (c *Config) CamAudio(camName string) bool {
	if ov := c.override(camName); ov.Audio != nil {
		return *ov.Audio
	}
	return c.Audio
}

// CamSnapshot says whether the scheduled snapshots include the camera: its
// saved option, else SNAPSHOT_CAMERAS. ok is false when neither is set.
func (c *Config) CamSnapshot(camName string) (on, ok bool) {
	if ov := c.override(camName); ov.Snapshot != nil {
		return *ov.Snapshot, true
	}
	if len(c.SnapshotCameras) == 0 {
		return false, false
	}
	key := normalizeCamName(camName)
	return slices.ContainsFunc(c.SnapshotCameras, func(s string) bool { return normalizeCamName(s) == key }), true
}

// CamRecord returns the effective record setting for a camera.
func (c *Config) CamRecord(camName string) bool {
	if ov := c.override(camName); ov.Record != nil {
		return *ov.Record
	}
	return c.RecordAll
}

// CamWebRTCProfile returns the effective WebRTC profile for a camera.
func (c *Config) CamWebRTCProfile(camName string) string {
	key := normalizeCamName(camName)
	if ov, ok := c.CamOverrides[key]; ok && ov.WebRTCProfile != nil {
		return *ov.WebRTCProfile
	}
	return c.WebRTCProfile
}

// CamRTSPURL returns the URL of the camera's own RTSP server, or "". It has
// the login of the camera: do not log it.
func (c *Config) CamRTSPURL(camName string) string {
	if ov := c.CamOverrides[normalizeCamName(camName)]; ov.RTSPURL != nil {
		return *ov.RTSPURL
	}
	return ""
}

// DefaultGwellPort is gwell-proxy's HTTP port when GWELL_PORT is unset.
const DefaultGwellPort = 5081

// GwellProxyPort is the loopback port gwell-proxy serves its streams on.
func (c *Config) GwellProxyPort() int {
	if c.GwellPort <= 0 {
		return DefaultGwellPort
	}
	return c.GwellPort
}

// CamONVIFPort returns the camera's own ONVIF port, if it has one.
func (c *Config) CamONVIFPort(camName string) (int, bool) {
	ov, ok := c.CamOverrides[normalizeCamName(camName)]
	if !ok || ov.ONVIFPort == nil || *ov.ONVIFPort <= 0 {
		return 0, false
	}
	return *ov.ONVIFPort, true
}

// CamSubstreamWidth returns the width of the camera's substream; 0 is
// no substream of a set width. The camera's own codec setting wins over
// the width for all cameras.
func (c *Config) CamSubstreamWidth(camName string) int {
	ov := c.override(camName)
	if ov.SubstreamWidth != nil {
		return *ov.SubstreamWidth
	}
	if ov.SubstreamCodec != nil && isH264(*ov.SubstreamCodec) {
		return 0
	}
	return c.SubstreamWidth
}

// CamFullSubstream says whether the camera wants an H.264 substream in
// the size of its main stream. CamSubstreamWidth wins when it is above 0.
func (c *Config) CamFullSubstream(camName string) bool {
	if c.noSubstreamPresets || c.CamSubstreamWidth(camName) > 0 {
		return false
	}
	if ov := c.override(camName); ov.SubstreamCodec != nil {
		return isH264(*ov.SubstreamCodec)
	}
	return isH264(c.SubstreamCodec)
}

// FullSubstreams says whether SUBSTREAM_CODEC asks for H.264 for a camera.
func (c *Config) FullSubstreams() bool {
	if c.noSubstreamPresets {
		return false
	}
	on := isH264(c.SubstreamCodec)
	for _, ov := range c.CamOverrides {
		on = on || (ov.SubstreamCodec != nil && isH264(*ov.SubstreamCodec))
	}
	return on
}

func isH264(codec string) bool {
	return strings.EqualFold(strings.TrimSpace(codec), "h264")
}

// CamSubstream says whether the camera wants a substream from its SD
// channel. CamSubstreamWidth and CamFullSubstream win.
func (c *Config) CamSubstream(camName string) bool {
	if ov := c.override(camName); ov.Substream != nil {
		return *ov.Substream
	}
	return c.Substream
}

// Values of PTZ_INVERT_<CAM>: turn the pan/tilt directions around always,
// never, or as the flip settings of the camera ask for.
const (
	PTZInvertYes    = "yes"
	PTZInvertNo     = "no"
	PTZInvertFollow = "follow"
)

// CamAutoWake returns AUTO_WAKE_<CAM>; ok is false when it is not set.
func (c *Config) CamAutoWake(camName string) (on, ok bool) {
	if ov := c.override(camName); ov.AutoWake != nil {
		return *ov.AutoWake, true
	}
	return false, false
}

// CamPTZInvert returns PTZ_INVERT_<CAM>, or "" when it is not set.
func (c *Config) CamPTZInvert(camName string) string {
	return c.override(camName).PTZInvert
}

func parsePTZInvert(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yes", "true", "1", "on":
		return PTZInvertYes
	case "no", "false", "0", "off":
		return PTZInvertNo
	case "follow":
		return PTZInvertFollow
	}
	return ""
}

// CamSplitLenses says whether each lens of the camera gets a stream of its
// own. The streams need a go2rtc preset.
func (c *Config) CamSplitLenses(camName string) bool {
	if c.noSubstreamPresets {
		return false
	}
	if ov := c.override(camName); ov.SplitLenses != nil {
		return *ov.SplitLenses
	}
	return c.SplitLenses
}

// MaxSubstreamWidth caps SUBSTREAM_WIDTH. The preset's 1.2 Mbps and
// 15 fps limits make a larger width cost CPU for no gain.
const MaxSubstreamWidth = 1280

// EvenWidth rounds a substream width down to even, as libx264 needs,
// and caps it at MaxSubstreamWidth. Below 2 is 0, which is off.
func EvenWidth(n int) int {
	if n < 2 {
		return 0
	}
	return min(n, MaxSubstreamWidth) &^ 1
}

// SubstreamWidths returns each substream width in use, sorted, without 0.
func (c *Config) SubstreamWidths() []int {
	seen := map[int]bool{}
	if c.SubstreamWidth > 0 {
		seen[c.SubstreamWidth] = true
	}
	for _, ov := range c.CamOverrides {
		if ov.SubstreamWidth != nil && *ov.SubstreamWidth > 0 {
			seen[*ov.SubstreamWidth] = true
		}
	}
	out := make([]int, 0, len(seen))
	for w := range seen {
		out = append(out, w)
	}
	slices.Sort(out)
	return out
}

// WebRTCSubstreamWidth is the width of the SUBSTREAM substream of a
// WebRTC camera whose main stream asks for a profile.
const WebRTCSubstreamWidth = 640

// PresetWidths returns each width go2rtc needs a substream preset for:
// SubstreamWidths and WebRTCSubstreamWidth, because a user can turn on the
// substream of a camera while go2rtc runs.
func (c *Config) PresetWidths() []int {
	widths := c.SubstreamWidths()
	if c.noSubstreamPresets || slices.Contains(widths, WebRTCSubstreamWidth) {
		return widths
	}
	widths = append(widths, WebRTCSubstreamWidth)
	slices.Sort(widths)
	return widths
}

// SubstreamPresets says whether go2rtc has the PresetWidths presets.
func (c *Config) SubstreamPresets() bool {
	return !c.noSubstreamPresets
}

// DisableSubstreams turns off the substreams and lens streams that need a
// go2rtc preset, for a go2rtc the bridge does not configure.
func (c *Config) DisableSubstreams() {
	c.noSubstreamPresets = true
	c.SubstreamWidth = 0
	for k, ov := range c.CamOverrides {
		ov.SubstreamWidth = nil
		c.CamOverrides[k] = ov
	}
}

func normalizeCamName(name string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(name), " ", "_"))
}

func parseLogLevel(s string) zerolog.Level {
	switch strings.ToLower(s) {
	case "trace":
		return zerolog.TraceLevel
	case "debug":
		return zerolog.DebugLevel
	case "info":
		return zerolog.InfoLevel
	case "warn", "warning":
		return zerolog.WarnLevel
	case "error":
		return zerolog.ErrorLevel
	default:
		return zerolog.InfoLevel
	}
}
