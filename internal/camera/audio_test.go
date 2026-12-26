package camera

import (
	"context"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/lanresolve"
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
	if p := puts(); len(p) != 1 || !strings.HasSuffix(p[0], "&audio=false") {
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
