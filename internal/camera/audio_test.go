package camera

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/lanresolve"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestSetAudio_AddsAudioFalseAndRestartsOnce(t *testing.T) {
	r := &scriptedResolver{result: lanresolve.Result{Verified: true, Source: "cloud"}, checkOK: true}
	mgr, _ := newLanIPTestManager(t, r)
	cam := streamingV3(t, mgr, "pet_cam", "192.168.4.140")
	cam.SetAudioOn(true)
	api, puts := putRecorder(t)
	mgr.SetGo2RTCAPI(api)
	var reasons []string
	mgr.OnStreamRestart(func(_ *Camera, reason string) { reasons = append(reasons, reason) })

	_ = mgr.SetAudio(context.Background(), "pet_cam", false)
	if cam.GetAudioOn() {
		t.Fatal("audio still on")
	}
	if p := puts(); len(p) != 1 || !strings.HasSuffix(p[0], "&audio=false"+stallParam) {
		t.Fatalf("go2rtc puts = %v, want one with audio=false", p)
	}
	if len(reasons) != 1 || reasons[0] != "audio off" {
		t.Errorf("restart reasons = %v", reasons)
	}

	// Same value again: the stream is left alone.
	_ = mgr.SetAudio(context.Background(), "pet_cam", false)
	if len(puts()) != 1 {
		t.Errorf("unchanged audio restarted the stream: %v", puts())
	}

	_ = mgr.SetAudio(context.Background(), "pet_cam", true)
	if p := puts(); len(p) != 2 || strings.Contains(p[1], "audio=false") {
		t.Errorf("go2rtc puts = %v, want a second without audio=false", p)
	}
}

func TestAudioCodec(t *testing.T) {
	cam := NewCamera(wyzeapi.CameraInfo{Name: "porch", Model: "HL_CAM4"}, "hd", true, false)
	mgr, _ := newTestManager(t)
	see := func(medias ...any) {
		mgr.observeVideo(cam, &go2rtcmgr.StreamInfo{Producers: []go2rtcmgr.ProducerInfo{{RemoteAddr: "10.0.0.2", Medias: medias}}}, time.Now(), false)
	}
	mgr.observeVideo(cam, &go2rtcmgr.StreamInfo{Producers: []go2rtcmgr.ProducerInfo{{URL: "wyze://"}}}, time.Now(), false)
	if _, known := cam.AudioCodec(); known {
		t.Error("codec known before a connection")
	}
	see("video, recvonly, H264", "audio, sendonly, PCML/16000/1", "audio, recvonly, PCMU/8000/1, PCMA/8000")
	if codec, _ := cam.AudioCodec(); codec != "PCMU/8000/1" {
		t.Errorf("codec %q", codec)
	}
	// A connection with the audio off says nothing about the camera.
	cam.SetAudioOn(false)
	see("video, recvonly, H264")
	if codec, _ := cam.AudioCodec(); codec != "PCMU/8000/1" {
		t.Errorf("codec with the audio off %q", codec)
	}
	cam.SetAudioOn(true)
	see("video, recvonly, H264")
	if codec, known := cam.AudioCodec(); codec != "" || !known {
		t.Errorf("camera with no sound: %q %v", codec, known)
	}
}
