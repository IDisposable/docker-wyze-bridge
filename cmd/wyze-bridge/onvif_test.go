package main

import (
	"maps"
	"testing"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/onvif"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// Each lens is a device with its own MAC, and moves the camera's motor.
func TestONVIFCamerasLenses(t *testing.T) {
	mgr := camera.NewManager(&config.Config{SplitLenses: true}, nil, nil, zerolog.Nop())
	mgr.InjectCamera("yard", camera.NewCamera(wyzeapi.CameraInfo{Name: "yard", Nickname: "Yard", Model: "GW_DUO", MAC: "AABBCCDDEEFF", LanIP: "10.0.0.2"}, "hd", true, false))

	macs := map[string]bool{onvif.SubMAC("AABBCCDDEEFF"): true}
	names := map[string]string{}
	for _, c := range onvifCameras(&config.Config{}, mgr) {
		if macs[c.MAC] {
			t.Errorf("%s: MAC %s is in use", c.Name, c.MAC)
		}
		macs[c.MAC] = true
		if c.Audio != (onvif.Audio{}) {
			t.Errorf("%s: gwell-proxy has no sound, got %+v", c.Name, c.Audio)
		}
		names[c.Name] = c.Nickname + "/" + c.PTZName
	}
	want := map[string]string{"yard": "Yard/", "yard_lens1": "Yard lens 1/yard", "yard_lens2": "Yard lens 2/yard"}
	if !maps.Equal(names, want) {
		t.Errorf("devices %v\nwant %v", names, want)
	}
}

func TestONVIFCamerasSubstream(t *testing.T) {
	t.Setenv("STATE_DIR", t.TempDir())
	t.Setenv("SUBSTREAM_PAN4", "true")
	t.Setenv("SUBSTREAM_WIDTH_PAN3", "854")
	t.Setenv("SUBSTREAM_PAN2", "true")
	t.Setenv("SUBSTREAM_CODEC_PANV3", "h264")
	t.Setenv("ONVIF_PORT_PAN4_SUB", "8601")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	mgr := camera.NewManager(cfg, nil, nil, zerolog.Nop())
	for name, model := range map[string]string{"pan4": "HL_PAN4", "pan3": "HL_PAN3", "pan2": "HL_PAN2", "panv3": "HL_PAN3", "plain": "HL_PAN4"} {
		mgr.InjectCamera(name, camera.NewCamera(wyzeapi.CameraInfo{Name: name, Nickname: name, Model: model, MAC: "AABBCCDDEEFF", LanIP: "10.0.0.2"}, "hd", true, false))
	}

	got := map[string]string{}
	for _, c := range onvifCameras(cfg, mgr) {
		if !c.PTZ {
			got[c.Name] = "no ptz"
		} else {
			got[c.Name] = c.PTZName
		}
		sd := c.Name != "panv3_sub"
		if sub := c.PTZName != ""; sub && (c.MAC != "A8BBCCDDEEFF" || c.SD != sd || c.Nickname != c.PTZName+" (sub)") {
			t.Errorf("%+v", c)
		}
		if c.Audio != onvif.ParseAudio("PCMU/8000/1") {
			t.Errorf("%s: audio %+v", c.Name, c.Audio)
		}
		if want := map[string]int{"pan3_sub": 854}[c.Name]; c.Width != want {
			t.Errorf("%s: width %d, want %d", c.Name, c.Width, want)
		}
	}
	want := map[string]string{
		"pan4": "", "pan3": "", "pan2": "", "panv3": "", "plain": "",
		"pan4_sub": "pan4", "pan3_sub": "pan3", "pan2_sub": "no ptz", "panv3_sub": "panv3",
	}
	if !maps.Equal(got, want) {
		t.Errorf("devices %v\nwant %v", got, want)
	}
	if p, ok := cfg.CamONVIFPort("pan4_sub"); !ok || p != 8601 {
		t.Errorf("port of pan4_sub: %d %t", p, ok)
	}
	if _, ok := cfg.CamONVIFPort("pan4"); ok {
		t.Error("the main device got the port of the substream")
	}
}

func TestBridgePorts(t *testing.T) {
	cfg := &config.Config{BridgePort: 5080, Go2RTCRTSPPort: 8555, GwellEnabled: true}
	for port, want := range map[int]bool{5080: true, 5081: true, 1984: true, 8555: true, 8889: true, 8554: false} {
		if _, ok := bridgePorts(cfg)[port]; ok != want {
			t.Errorf("port %d: reserved %v, want %v", port, ok, want)
		}
	}
	cfg.Go2RTCURL, cfg.GwellEnabled = "http://frigate:1984", false
	if got := bridgePorts(cfg); len(got) != 1 {
		t.Errorf("external go2rtc: %v, want the WebUI only", got)
	}
}

func TestONVIFRTSPCreds(t *testing.T) {
	tests := []struct {
		name       string
		cfg        config.Config
		user, pass string
		want       string
	}{
		{"global stream auth is the ONVIF user", config.Config{StreamAuth: "viewer:secret"}, "viewer", "secret", "viewer:secret"},
		{"ONVIF user differs", config.Config{StreamAuth: "viewer:secret"}, "admin", "other", ":"},
		{"same name, other password", config.Config{StreamAuth: "viewer:secret"}, "viewer", "other", ":"},
		{"per-camera stream auth has no RTSP user", config.Config{StreamAuth: "viewer:secret@front_door"}, "viewer", "secret", ":"},
		{"two entries have no RTSP user", config.Config{StreamAuth: "a:1|b:2"}, "a", "1", ":"},
		{"no stream auth", config.Config{}, "viewer", "secret", ":"},
		{"external go2rtc", config.Config{StreamAuth: "viewer:secret", Go2RTCURL: "http://nvr:1984"}, "viewer", "secret", ":"},
	}
	for i := range tests {
		tt := &tests[i]
		u, p := onvifRTSPCreds(&tt.cfg, tt.user, tt.pass)
		if got := u + ":" + p; got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestONVIFCredsDefaultGetsRTSPUser(t *testing.T) {
	cfg := config.Config{StreamAuth: "viewer:secret"}
	user, pass := onvifCreds(&cfg)
	if u, _ := onvifRTSPCreds(&cfg, user, pass); u != "viewer" {
		t.Errorf("the default ONVIF user should get the RTSP user in the URI, got %q", u)
	}
}
