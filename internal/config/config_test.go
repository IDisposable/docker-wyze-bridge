package config

import (
	"slices"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	// Clear any env that might interfere (devcontainer sets STATE_DIR, LOG_LEVEL, etc.)
	t.Setenv("WYZE_EMAIL", "")
	t.Setenv("WYZE_PASSWORD", "")
	t.Setenv("WYZE_API_ID", "")
	t.Setenv("WYZE_API_KEY", "")
	t.Setenv("STATE_DIR", "")
	t.Setenv("SNAPSHOT_PATH", "")
	t.Setenv("LOG_LEVEL", "")
	t.Setenv("BRIDGE_PORT", "")
	t.Setenv("QUALITY", "")
	t.Setenv("AUDIO", "")
	t.Setenv("MQTT_TOPIC", "")
	t.Setenv("MQTT_DISCOVERY_TOPIC", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if cfg.BridgePort != 5080 {
		t.Errorf("BridgePort = %d, want 5080", cfg.BridgePort)
	}
	if cfg.Quality != "hd" {
		t.Errorf("Quality = %q, want hd", cfg.Quality)
	}
	if !cfg.Audio {
		t.Error("Audio should default to true")
	}
	if cfg.MQTTTopic != "wyzebridge" {
		t.Errorf("MQTTTopic = %q, want wyzebridge", cfg.MQTTTopic)
	}
	if cfg.MQTTDiscoveryTopic != "homeassistant" {
		t.Errorf("MQTTDiscoveryTopic = %q, want homeassistant", cfg.MQTTDiscoveryTopic)
	}
	if cfg.StateDir != "/config" {
		t.Errorf("StateDir = %q, want /config", cfg.StateDir)
	}
}

func TestLoadPasswordDerivation(t *testing.T) {
	t.Setenv("WYZE_EMAIL", "user@example.com")
	t.Setenv("BRIDGE_PASSWORD", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if cfg.BridgePassword != "user" {
		t.Errorf("BridgePassword = %q, want 'user' derived from email", cfg.BridgePassword)
	}
}

func TestLoadMQTTHostEnablesMQTT(t *testing.T) {
	t.Setenv("MQTT_HOST", "mosquitto")
	t.Setenv("MQTT_ENABLED", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if !cfg.MQTTEnabled {
		t.Error("MQTT_HOST should implicitly enable MQTT")
	}
}

func TestCamOverrides(t *testing.T) {
	t.Setenv("QUALITY_FRONT_DOOR", "sd")
	t.Setenv("AUDIO_BACKYARD", "false")
	t.Setenv("RECORD_GARAGE", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if q := cfg.CamQuality("front_door"); q != "sd" {
		t.Errorf("CamQuality(front_door) = %q, want sd", q)
	}
	if q := cfg.CamQuality("unknown_cam"); q != cfg.Quality {
		t.Errorf("CamQuality(unknown) = %q, want default %q", q, cfg.Quality)
	}
	if a := cfg.CamAudio("backyard"); a {
		t.Error("CamAudio(backyard) should be false")
	}
	if r := cfg.CamRecord("garage"); !r {
		t.Error("CamRecord(garage) should be true")
	}
}

func TestCamWebRTCProfile(t *testing.T) {
	t.Setenv("WEBRTC_PROFILE", "2k")
	t.Setenv("WEBRTC_PROFILE_BULB_CAM", "none")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if p := cfg.CamWebRTCProfile("bulb cam"); p != "none" {
		t.Errorf("CamWebRTCProfile(bulb cam) = %q, want none", p)
	}
	if p := cfg.CamWebRTCProfile("porch"); p != "2k" {
		t.Errorf("CamWebRTCProfile(porch) = %q, want 2k", p)
	}
}

func TestCamONVIFPort(t *testing.T) {
	t.Setenv("ONVIF_PORT", "8700")
	t.Setenv("ONVIF_PORT_GARAGE", "8650")
	t.Setenv("ONVIF_PORT_PORCH", "nope")
	t.Setenv("ONVIF_CAMERA_PORTS", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.ONVIFPort != 8700 || cfg.ONVIFEnabled || !cfg.ONVIFDiscovery || !cfg.ONVIFCameraPorts {
		t.Errorf("globals: port=%d enabled=%v discovery=%v", cfg.ONVIFPort, cfg.ONVIFEnabled, cfg.ONVIFDiscovery)
	}
	if p, ok := cfg.CamONVIFPort("garage"); !ok || p != 8650 {
		t.Errorf("CamONVIFPort(garage) = %d %v, want 8650", p, ok)
	}
	if _, ok := cfg.CamONVIFPort("porch"); ok {
		t.Error("CamONVIFPort(porch) took a non-number")
	}
}

func TestNormalizeCamName(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"front door", "FRONT_DOOR"},
		{"  Backyard  ", "BACKYARD"},
		{"GARAGE", "GARAGE"},
		{"living room cam", "LIVING_ROOM_CAM"},
	}
	for _, tt := range tests {
		if got := normalizeCamName(tt.in); got != tt.want {
			t.Errorf("normalizeCamName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestParseLogLevel(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"trace", "trace"},
		{"debug", "debug"},
		{"info", "info"},
		{"warn", "warn"},
		{"warning", "warn"},
		{"error", "error"},
		{"garbage", "info"},
	}
	for _, tt := range tests {
		got := parseLogLevel(tt.in)
		if got.String() != tt.want {
			t.Errorf("parseLogLevel(%q) = %q, want %q", tt.in, got.String(), tt.want)
		}
	}
}

func TestLoadTUTKRemote(t *testing.T) {
	for value, want := range map[string]bool{"": true, "true": true, "false": false} {
		t.Setenv("TUTK_REMOTE", value)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if cfg.TUTKRemote != want {
			t.Errorf("TUTK_REMOTE=%q: TUTKRemote = %v, want %v", value, cfg.TUTKRemote, want)
		}
	}
}

func TestLoadLanIPDefaultsAndOverrides(t *testing.T) {
	// The LAN IP resolver and its subnet sweep are on unless turned off.
	// A value Load can't parse keeps the default instead of quietly
	// disabling the resolver.
	t.Setenv("LAN_IP_RESOLVE", "")
	t.Setenv("LAN_IP_SWEEP", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if !cfg.LanIPResolve || !cfg.LanIPSweep {
		t.Errorf("LAN IP resolver should default on: resolve=%v sweep=%v", cfg.LanIPResolve, cfg.LanIPSweep)
	}

	t.Setenv("LAN_IP_RESOLVE", "false")
	t.Setenv("LAN_IP_SWEEP", "no")
	cfg, _ = Load()
	if cfg.LanIPResolve || cfg.LanIPSweep {
		t.Errorf("LAN IP resolver should honor opt-out: resolve=%v sweep=%v", cfg.LanIPResolve, cfg.LanIPSweep)
	}

	// Garbage keeps the default rather than silently disabling.
	t.Setenv("LAN_IP_RESOLVE", "maybe")
	cfg, _ = Load()
	if !cfg.LanIPResolve {
		t.Error("unparseable LAN_IP_RESOLVE should fall back to the default (true)")
	}
}

func TestLoadLanIPRecheck(t *testing.T) {
	// LAN_IP_RECHECK defaults to 2m, takes a Go duration like 30s, and 0
	// turns the periodic recheck of streaming cameras off.
	t.Setenv("LAN_IP_RECHECK", "")
	cfg, _ := Load()
	if cfg.LanIPRecheck != 2*time.Minute {
		t.Errorf("LanIPRecheck default = %v, want 2m", cfg.LanIPRecheck)
	}
	t.Setenv("LAN_IP_RECHECK", "0")
	cfg, _ = Load()
	if cfg.LanIPRecheck != 0 {
		t.Errorf("LAN_IP_RECHECK=0 should disable, got %v", cfg.LanIPRecheck)
	}
	t.Setenv("LAN_IP_RECHECK", "30s")
	cfg, _ = Load()
	if cfg.LanIPRecheck != 30*time.Second {
		t.Errorf("LAN_IP_RECHECK=30s parsed as %v", cfg.LanIPRecheck)
	}
}

func TestMQTTEnabledFalseWinsOverHost(t *testing.T) {
	t.Setenv("MQTT_HOST", "core-mosquitto")
	t.Setenv("MQTT_ENABLED", "false")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.MQTTEnabled {
		t.Error("MQTT_ENABLED=false should keep MQTT off even when MQTT_HOST is set")
	}
}

func TestCamSubstreamWidth(t *testing.T) {
	t.Setenv("SUBSTREAM_WIDTH", "1920")
	t.Setenv("SUBSTREAM_WIDTH_DOORBELL", "641")
	t.Setenv("SUBSTREAM_WIDTH_GARAGE", "0")
	t.Setenv("SUBSTREAM_WIDTH_PORCH", "nope")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for cam, want := range map[string]int{"driveway": 1280, "doorbell": 640, "garage": 0, "porch": 1280} {
		if got := cfg.CamSubstreamWidth(cam); got != want {
			t.Errorf("CamSubstreamWidth(%s) = %d, want %d", cam, got, want)
		}
	}
	if got := cfg.SubstreamWidths(); len(got) != 2 || got[0] != 640 || got[1] != 1280 {
		t.Errorf("SubstreamWidths = %v, want [640 1280]", got)
	}
	cfg.DisableSubstreams()
	if len(cfg.SubstreamWidths()) != 0 || cfg.CamSubstreamWidth("doorbell") != 0 {
		t.Errorf("after DisableSubstreams: %v", cfg.SubstreamWidths())
	}
}

func TestCamSubstream(t *testing.T) {
	t.Setenv("SUBSTREAM", "true")
	t.Setenv("SUBSTREAM_GARAGE", "false")
	t.Setenv("SUBSTREAM_WIDTH", "640")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for cam, want := range map[string]bool{"driveway": true, "garage": false} {
		if got := cfg.CamSubstream(cam); got != want {
			t.Errorf("CamSubstream(%s) = %v, want %v", cam, got, want)
		}
	}
	if _, ok := cfg.CamOverrides["WIDTH"]; ok {
		t.Error("SUBSTREAM_WIDTH made an override for camera WIDTH")
	}
}

func TestCamFullSubstream(t *testing.T) {
	t.Setenv("SUBSTREAM_CODEC_PAN4", "H264")
	t.Setenv("SUBSTREAM_CODEC_GARAGE", "none")
	t.Setenv("SUBSTREAM_CODEC_PORCH", "h264")
	t.Setenv("SUBSTREAM_WIDTH_PORCH", "854")
	for _, tt := range []struct {
		width, codec string
		full         map[string]bool
		widths       map[string]int
	}{
		{"0", "", map[string]bool{"pan4": true}, map[string]int{"porch": 854}},
		{"0", "h264", map[string]bool{"pan4": true, "driveway": true}, map[string]int{"porch": 854}},
		{"640", "", map[string]bool{"pan4": true}, map[string]int{"porch": 854, "driveway": 640, "garage": 640}},
		{"640", "h264", map[string]bool{"pan4": true}, map[string]int{"porch": 854, "driveway": 640, "garage": 640}},
		{"0", "vp9", map[string]bool{"pan4": true}, map[string]int{"porch": 854}},
	} {
		t.Setenv("SUBSTREAM_WIDTH", tt.width)
		t.Setenv("SUBSTREAM_CODEC", tt.codec)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		for _, cam := range []string{"pan4", "garage", "porch", "driveway"} {
			if got := cfg.CamFullSubstream(cam); got != tt.full[cam] {
				t.Errorf("width %s codec %q: CamFullSubstream(%s) = %v", tt.width, tt.codec, cam, got)
			}
			if got := cfg.CamSubstreamWidth(cam); got != tt.widths[cam] {
				t.Errorf("width %s codec %q: CamSubstreamWidth(%s) = %d, want %d", tt.width, tt.codec, cam, got, tt.widths[cam])
			}
		}
		if _, ok := cfg.CamOverrides["CODEC"]; ok {
			t.Error("SUBSTREAM_CODEC made an override for camera CODEC")
		}
		if !cfg.FullSubstreams() {
			t.Error("FullSubstreams = false")
		}
		cfg.DisableSubstreams()
		if cfg.FullSubstreams() || cfg.CamFullSubstream("pan4") {
			t.Error("DisableSubstreams left a full-size substream")
		}
	}
	if (&Config{}).FullSubstreams() {
		t.Error("FullSubstreams with no setting")
	}
}

func TestEvenWidth(t *testing.T) {
	for in, want := range map[int]int{-5: 0, 0: 0, 1: 0, 2: 2, 641: 640, 1280: 1280, 1281: 1280, 7680: 1280} {
		if got := EvenWidth(in); got != want {
			t.Errorf("EvenWidth(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestPresetWidths(t *testing.T) {
	if got := (&Config{}).PresetWidths(); !slices.Equal(got, []int{WebRTCSubstreamWidth}) {
		t.Errorf("PresetWidths with no setting = %v", got)
	}
	on, width := true, 1280
	cfg := &Config{CamOverrides: map[string]CamOverride{
		"DOORBELL": {Substream: &on},
		"GARAGE":   {SubstreamWidth: &width},
	}}
	if got := cfg.PresetWidths(); !slices.Equal(got, []int{WebRTCSubstreamWidth, 1280}) {
		t.Errorf("PresetWidths = %v, want [%d 1280]", got, WebRTCSubstreamWidth)
	}
	cfg.SubstreamWidth = WebRTCSubstreamWidth
	if got := cfg.PresetWidths(); !slices.Equal(got, []int{WebRTCSubstreamWidth, 1280}) {
		t.Errorf("PresetWidths with SUBSTREAM_WIDTH=%d = %v", WebRTCSubstreamWidth, got)
	}
	cfg.DisableSubstreams()
	if got := cfg.PresetWidths(); len(got) != 0 || cfg.SubstreamPresets() {
		t.Errorf("after DisableSubstreams: PresetWidths = %v, SubstreamPresets = %v", got, cfg.SubstreamPresets())
	}
	if !cfg.CamSubstream("doorbell") {
		t.Error("DisableSubstreams turned off SUBSTREAM")
	}
}

func TestCamRTSPURL(t *testing.T) {
	t.Setenv("RTSP_URL_COOP", "rtsp://u:p=1@192.0.2.5:554/stream0")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if u := cfg.CamRTSPURL("coop"); u != "rtsp://u:p=1@192.0.2.5:554/stream0" {
		t.Errorf("CamRTSPURL(coop) = %q", u)
	}
	if u := cfg.CamRTSPURL("yard"); u != "" {
		t.Errorf("CamRTSPURL(yard) = %q, want none", u)
	}
}

func TestCamSplitLenses(t *testing.T) {
	t.Setenv("SPLIT_LENSES_GARAGE", "false")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.CamSplitLenses("yard") || cfg.CamSplitLenses("garage") {
		t.Errorf("yard %v, garage %v, want true false", cfg.CamSplitLenses("yard"), cfg.CamSplitLenses("garage"))
	}
	cfg.DisableSubstreams()
	if cfg.CamSplitLenses("yard") {
		t.Error("lens streams stay on with a go2rtc that has no presets")
	}
}

func TestCamPTZInvert(t *testing.T) {
	for raw, want := range map[string]string{"YES": PTZInvertYes, "false": PTZInvertNo, "Follow": PTZInvertFollow, "maybe": "", "": ""} {
		t.Setenv("PTZ_INVERT_FRONT_DOOR", raw)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.CamPTZInvert("front_door"); got != want {
			t.Errorf("PTZ_INVERT_FRONT_DOOR=%q: %q, want %q", raw, got, want)
		}
	}
}
