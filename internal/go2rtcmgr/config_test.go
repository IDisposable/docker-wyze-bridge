package go2rtcmgr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestConfigBuilder_Build(t *testing.T) {
	b := NewConfigBuilder("warn", "stun:stun.l.google.com:19302", "192.168.1.50")
	b.AddExtraStream(StreamEntry{
		Name: "front_door",
		URL:  "wyze://192.168.1.10?uid=XXX&enr=YYY&mac=AABBCCDDEEFF&model=WYZEDB3&subtype=hd&dtls=true",
	})
	b.AddExtraStream(StreamEntry{
		Name: "backyard",
		URL:  "wyze://192.168.1.11?uid=ZZZ&enr=WWW&mac=001122334455&model=WYZE_CAKP2JFUS&subtype=hd&dtls=true",
	})

	cfg := b.Build()

	if cfg.Log.Level != "warn" {
		t.Errorf("Log.Level = %q, want warn", cfg.Log.Level)
	}
	if cfg.API.Listen != ":1984" {
		t.Errorf("API.Listen = %q, want :1984", cfg.API.Listen)
	}
	if cfg.API.Origin != "*" {
		t.Errorf("API.Origin = %q, want *", cfg.API.Origin)
	}
	if cfg.RTSP.Listen != ":8554" {
		t.Errorf("RTSP.Listen = %q, want :8554", cfg.RTSP.Listen)
	}
	if cfg.WebRTC.Listen != ":8889" {
		t.Errorf("WebRTC.Listen = %q, want :8889", cfg.WebRTC.Listen)
	}
	if len(cfg.WebRTC.Candidates) != 1 || cfg.WebRTC.Candidates[0] != "192.168.1.50:8889" {
		t.Errorf("WebRTC.Candidates = %v, want [192.168.1.50:8889]", cfg.WebRTC.Candidates)
	}
	if len(cfg.WebRTC.ICEServers) != 1 {
		t.Errorf("ICEServers length = %d, want 1", len(cfg.WebRTC.ICEServers))
	}
	if len(cfg.Streams) != 2 {
		t.Errorf("Streams length = %d, want 2", len(cfg.Streams))
	}
	if _, ok := cfg.Streams["front_door"]; !ok {
		t.Error("missing front_door stream")
	}
}

func TestConfigBuilder_NoWBIP(t *testing.T) {
	b := NewConfigBuilder("info", "", "")
	cfg := b.Build()

	if len(cfg.WebRTC.Candidates) != 0 {
		t.Errorf("Candidates should be empty when WB_IP is not set, got %v", cfg.WebRTC.Candidates)
	}
	if len(cfg.WebRTC.ICEServers) != 0 {
		t.Errorf("ICEServers should be empty when no STUN server, got %v", cfg.WebRTC.ICEServers)
	}
}

func TestConfigBuilder_WriteConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "go2rtc.yaml")

	b := NewConfigBuilder("info", "stun:stun.l.google.com:19302", "")
	b.AddExtraStream(StreamEntry{
		Name: "test_cam",
		URL:  "wyze://10.0.0.1?uid=ABC&enr=DEF&mac=AABB&model=HL_CAM4&subtype=hd&dtls=true",
	})

	if err := b.WriteConfig(path); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	content := string(data)
	if !strings.Contains(content, "test_cam") {
		t.Error("config file should contain test_cam stream")
	}

	// Verify it's valid YAML
	var parsed Go2RTCConfig
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal written config: %v", err)
	}
	if parsed.API.Listen != ":1984" {
		t.Errorf("parsed API.Listen = %q, want :1984", parsed.API.Listen)
	}
}

func TestConfigBuilder_SubstreamPresets(t *testing.T) {
	b := NewConfigBuilder("info", "", "")
	if cfg := b.Build(); cfg.FFmpeg != nil {
		t.Errorf("no widths: FFmpeg = %v, want nil", cfg.FFmpeg)
	}
	b.SetSubstreamWidths([]int{640, 1280})
	cfg := b.Build()
	if len(cfg.FFmpeg) != 2 {
		t.Fatalf("FFmpeg = %v, want two presets", cfg.FFmpeg)
	}
	if args := cfg.FFmpeg["h264/sub640"]; !strings.Contains(args, "-vf scale=640:-2") || !strings.Contains(args, "libx264") || !strings.Contains(args, oneSlice) {
		t.Errorf("h264/sub640 = %q", args)
	}
	if got, want := SubstreamSource("porch", 1280), "ffmpeg:porch#video=h264/sub1280#audio=copy"; got != want {
		t.Errorf("SubstreamSource = %q, want %q", got, want)
	}
	full := NewConfigBuilder("info", "", "")
	full.SetFullSubstream(true)
	args := full.Build().FFmpeg["h264/full"]
	if !strings.Contains(args, "libx264") || !strings.Contains(args, oneSlice) || strings.Contains(args, "scale=") || strings.Contains(args, "-level") {
		t.Errorf("h264/full = %q, want H.264 with no scale and no level", args)
	}
	if got, want := FullSubstreamSource("porch"), "ffmpeg:porch#video=h264/full#audio=copy"; got != want {
		t.Errorf("FullSubstreamSource = %q, want %q", got, want)
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "h264/sub1280:") {
		t.Errorf("YAML has no preset:\n%s", data)
	}
}

func TestConfigBuilder_LensPresets(t *testing.T) {
	b := NewConfigBuilder("info", "", "")
	b.SetLensPresets([][2]int{{1, 1}, {1200, 1080}})
	presets := b.Build().FFmpeg
	for name, crop := range map[string]string{
		"h264/lens1of2":         "-vf crop=iw:ih*1/2:0:ih*0/2",
		"h264/lens2of2":         "-vf crop=iw:ih*1/2:0:ih*1/2",
		"h264/lens1of1200x1080": "-vf crop=iw:ih*1200/2280:0:ih*0/2280",
		"h264/lens2of1200x1080": "-vf crop=iw:ih*1080/2280:0:ih*1200/2280",
	} {
		if args := presets[name]; !strings.Contains(args, crop) || !strings.Contains(args, "libx264") || !strings.Contains(args, oneSlice) {
			t.Errorf("%s = %q, want %q", name, args, crop)
		}
	}
	if got, want := LensSource("yard", 2, [2]int{1, 1}), "ffmpeg:yard#video=h264/lens2of2#audio=copy"; got != want {
		t.Errorf("LensSource = %q, want %q", got, want)
	}
}

// go2rtc refuses a file with two ffmpeg sections.
func TestWriteConfig_MergesTheOperatorsFFmpeg(t *testing.T) {
	b := NewConfigBuilder("info", "", "")
	b.SetLensPresets([][2]int{{1, 1}})
	b.AppendRawYAML("ffmpeg:\n  bin: /opt/ffmpeg\n  h264/lens2of2: mine\npublish:\n  cam: rtmp://example/live\n")
	path := filepath.Join(t.TempDir(), "go2rtc.yaml")
	if err := b.WriteConfig(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		FFmpeg  map[string]string `yaml:"ffmpeg"`
		Publish map[string]string `yaml:"publish"`
	}
	if err := yaml.Unmarshal(data, &got); err != nil {
		t.Fatalf("%v in\n%s", err, data)
	}
	if got.FFmpeg["bin"] != "/opt/ffmpeg" || got.FFmpeg["h264/lens2of2"] != "mine" || got.FFmpeg["h264/lens1of2"] == "" || got.Publish["cam"] == "" {
		t.Errorf("config = %+v", got)
	}
}
