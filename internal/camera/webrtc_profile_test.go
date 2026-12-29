package camera

import (
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func newBulbCam(name string) *Camera {
	return NewCamera(wyzeapi.CameraInfo{
		Name:  name,
		Model: "HL_BC",
		MAC:   "AABBCCDD" + strings.ToUpper(name),
	}, "hd", true, false)
}

func TestStreamSourceFor_WebRTCProfile(t *testing.T) {
	cases := []struct {
		name    string
		global  string
		want    string
		wantNot string
	}{
		{"unset", "", "#format=wyze#profile=2k", ""},
		{"none", "none", "#format=wyze", "profile="},
		{"global 2k", "2k", "#format=wyze#profile=2k", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr, _ := newTestManager(t)
			mgr.cfg.WebRTCProfile = tc.global
			cam := newBulbCam("bulb")

			u, proto := mgr.streamSourceFor(cam)
			if proto != "webrtc" {
				t.Fatalf("protocol = %q, want webrtc", proto)
			}
			if !strings.HasSuffix(u, tc.want) {
				t.Errorf("URL %q does not end in %q", u, tc.want)
			}
			if tc.wantNot != "" && strings.Contains(u, tc.wantNot) {
				t.Errorf("URL %q contains %q", u, tc.wantNot)
			}
		})
	}
}

func TestStreamSourceFor_WebRTCProfilePerCamera(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.WebRTCProfile = "2k"
	off := "none"
	mgr.cfg.CamOverrides = map[string]config.CamOverride{"BULB": {WebRTCProfile: &off}}

	if u, _ := mgr.streamSourceFor(newBulbCam("bulb")); strings.Contains(u, "profile=") {
		t.Errorf("per-camera none: got %q", u)
	}
	if u, _ := mgr.streamSourceFor(newBulbCam("porch")); !strings.HasSuffix(u, "#profile=2k") {
		t.Errorf("global 2k: got %q", u)
	}
}

func TestStreamSourceFor_HDProfileDefault(t *testing.T) {
	// With no WEBRTC_PROFILE, a Bulb Cam at hd asks for 2k, at sd for
	// nothing. A model with no HDProfile asks for nothing.
	mgr, _ := newTestManager(t)

	sd := newBulbCam("bulb")
	sd.SetQuality("sd")
	if u, _ := mgr.streamSourceFor(sd); strings.Contains(u, "profile=") {
		t.Errorf("Bulb Cam at sd: got %q", u)
	}

	pro := NewCamera(wyzeapi.CameraInfo{Name: "front", Model: "AN_RDB1", MAC: "AABBCCDDFF01"}, "hd", true, false)
	if u, _ := mgr.streamSourceFor(pro); strings.Contains(u, "profile=") {
		t.Errorf("Doorbell Pro 2 at hd: got %q", u)
	}
}
