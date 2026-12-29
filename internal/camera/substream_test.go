package camera

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// streamRecorder is a go2rtc stand-in that keeps each PUT name=src and
// each DELETE.
type streamRecorder struct {
	mu      sync.Mutex
	put     map[string]string
	deleted []string
}

func newStreamRecorder(t *testing.T) (*streamRecorder, *go2rtcmgr.APIClient) {
	t.Helper()
	rec := &streamRecorder{put: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		switch {
		case r.URL.Path == "/api/streams" && r.Method == http.MethodPut:
			rec.put[r.URL.Query().Get("name")] = r.URL.Query().Get("src")
		case r.URL.Path == "/api/streams" && r.Method == http.MethodDelete:
			rec.deleted = append(rec.deleted, r.URL.Query().Get("src"))
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return rec, go2rtcmgr.NewAPIClient(srv.URL, zerolog.Nop())
}

func TestRegisterStreamAddsSubstream(t *testing.T) {
	rec, client := newStreamRecorder(t)
	mgr, _ := newTestManager(t)
	mgr.cfg.SubstreamWidth = 1280
	zero := 0
	mgr.cfg.CamOverrides["PORCH"] = config.CamOverride{SubstreamWidth: &zero}

	for _, name := range []string{"driveway", "porch"} {
		cam := NewCamera(wyzeapi.CameraInfo{Name: name, Model: "HL_CFL2", MAC: "80482CAE63" + name[:2]}, "hd", true, false)
		cam.SetForceWebRTC(true)
		mgr.cameras[name] = cam
		mgr.registerStream(context.Background(), client, cam)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if _, ok := rec.put["driveway"]; !ok {
		t.Fatalf("primary stream not added: %v", rec.put)
	}
	if got, want := rec.put["driveway_sub"], "ffmpeg:driveway#video=h264/sub1280#audio=copy"; got != want {
		t.Errorf("driveway_sub src = %q, want %q", got, want)
	}
	if _, ok := rec.put["porch_sub"]; ok {
		t.Error("porch has substream_width 0 but got a substream")
	}
}

// SUBSTREAM_CODEC wins over SUBSTREAM on each route.
func TestSubstreamSourceFullSize(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.Substream = true
	mgr.cfg.SubstreamCodec = "h264"
	for _, model := range []string{"HL_CAM3P", "GW_GC1", "GW_BE1", "HL_PAN4"} {
		cam := NewCamera(wyzeapi.CameraInfo{Name: "cam", Model: model, MAC: "AABBCCDDEEFF", LanIP: "10.0.0.2"}, "hd", true, false)
		if got, want := mgr.substreamSource(cam), "ffmpeg:cam#video=h264/full#audio=copy"; got != want {
			t.Errorf("%s: %q, want %q", model, got, want)
		}
	}
}

func TestDeleteStreamsRemovesSubstream(t *testing.T) {
	rec, client := newStreamRecorder(t)
	mgr, _ := newTestManager(t)
	mgr.cfg.SubstreamWidth = 640
	mgr.stopStreams(context.Background(), client, NewCamera(wyzeapi.CameraInfo{Name: "garage"}, "hd", true, false), true)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.deleted) != 2 || rec.deleted[0] != "garage" || rec.deleted[1] != "garage_sub" {
		t.Errorf("deleted = %v, want [garage garage_sub]", rec.deleted)
	}
}

func TestRegisterStreamAddsNativeSubstream(t *testing.T) {
	rec, client := newStreamRecorder(t)
	mgr, _ := newTestManager(t)
	mgr.cfg.Substream = true
	mgr.cfg.WebRTCProfile = "2k"
	width := 640
	mgr.cfg.CamOverrides["PATIO"] = config.CamOverride{SubstreamWidth: &width}

	tutk := NewCamera(wyzeapi.CameraInfo{Name: "garage", Model: "HL_CAM4", MAC: "80482CAE6301", LanIP: "192.0.2.5"}, "hd", true, false)
	patio := NewCamera(wyzeapi.CameraInfo{Name: "patio", Model: "HL_CAM4", MAC: "80482CAE6302", LanIP: "192.0.2.6"}, "hd", true, false)
	webrtc := NewCamera(wyzeapi.CameraInfo{Name: "porch", Model: "HL_CFL2", MAC: "80482CAE6303"}, "hd", true, false)
	webrtc.SetForceWebRTC(true)
	og := NewCamera(wyzeapi.CameraInfo{Name: "shed", Model: "GW_GC1", MAC: "80482CAE6304", LanIP: "192.0.2.7"}, "hd", true, false)
	v1 := NewCamera(wyzeapi.CameraInfo{Name: "kitchen", Model: "WYZEC1", MAC: "80482CAE6305", LanIP: "192.0.2.8"}, "hd", true, false)
	for _, cam := range []*Camera{tutk, patio, webrtc, og, v1} {
		mgr.cameras[cam.Name()] = cam
		mgr.registerStream(context.Background(), client, cam)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if got, want := rec.put["garage_sub"], tutk.SubstreamURL(); got != want || !strings.Contains(got, "subtype=sd") {
		t.Errorf("garage_sub src = %q, want %q with subtype=sd", got, want)
	}
	if got, want := rec.put["patio_sub"], "ffmpeg:patio#video=h264/sub640#audio=copy"; got != want {
		t.Errorf("patio_sub src = %q, want the width transcode %q", got, want)
	}
	if got := rec.put["porch"]; !strings.HasSuffix(got, "#format=wyze#profile=2k") {
		t.Errorf("porch src = %q, want the 2k profile", got)
	}
	if got, want := rec.put["porch_sub"], "ffmpeg:porch#video=h264/sub640#audio=copy"; got != want {
		t.Errorf("porch_sub src = %q, want the profile-less transcode %q", got, want)
	}
	if _, ok := rec.put["shed_sub"]; ok {
		t.Error("Gwell P2P camera got a native substream")
	}
	if !slices.Contains(rec.deleted, "shed_sub") {
		t.Errorf("deleted = %v, want shed_sub removed", rec.deleted)
	}
	if _, ok := rec.put["kitchen_sub"]; ok {
		t.Error("one-resolution camera got an SD substream")
	}
	if !mgr.HasSubstream("garage") || !mgr.HasSubstream("porch") || mgr.HasSubstream("shed") || mgr.HasSubstream("kitchen") {
		t.Error("HasSubstream: want garage and porch true, shed and kitchen false")
	}
}

func TestWebRTCSubstreamCopiesMainStream(t *testing.T) {
	for _, external := range []bool{false, true} {
		rec, client := newStreamRecorder(t)
		mgr, _ := newTestManager(t)
		mgr.cfg.Substream = true
		mgr.cfg.WebRTCProfile = "2k"
		none := "none"
		mgr.cfg.CamOverrides["FRONT_DOOR"] = config.CamOverride{WebRTCProfile: &none}
		if external {
			mgr.cfg.DisableSubstreams()
		}

		door := NewCamera(wyzeapi.CameraInfo{Name: "front_door", Model: "AN_RDB1", MAC: "80482CAE6306"}, "hd", true, false)
		porch := NewCamera(wyzeapi.CameraInfo{Name: "porch", Model: "HL_CFL2", MAC: "80482CAE6303"}, "hd", true, false)
		porch.SetForceWebRTC(true)
		for _, cam := range []*Camera{door, porch} {
			mgr.cameras[cam.Name()] = cam
			mgr.registerStream(context.Background(), client, cam)
		}

		rec.mu.Lock()
		if got, want := rec.put["front_door_sub"], "ffmpeg:front_door#video=copy#audio=copy"; got != want {
			t.Errorf("external=%v: front_door_sub src = %q, want %q", external, got, want)
		}
		want := "ffmpeg:porch#video=h264/sub640#audio=copy"
		if external {
			want = "ffmpeg:porch#video=copy#audio=copy"
		}
		if got := rec.put["porch_sub"]; got != want {
			t.Errorf("external=%v: porch_sub src = %q, want %q", external, got, want)
		}
		rec.mu.Unlock()
	}
}
