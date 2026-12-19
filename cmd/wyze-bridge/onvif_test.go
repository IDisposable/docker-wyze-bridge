package main

import (
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
)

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
	for _, tt := range tests {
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
