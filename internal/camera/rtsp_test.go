package camera

import (
	"context"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestParseRTSPURL(t *testing.T) {
	for raw, want := range map[string]string{
		"rtsp://192.0.2.5:554/stream0":             "rtsp://192.0.2.5:554/stream0",
		"rtsps://u:p@192.0.2.5:322/stream0":        "rtspx://u:p@192.0.2.5:322/stream0",
		" RTSP://u:a@b/c#d@192.0.2.5:554/stream0 ": "rtsp://u:a%40b%2Fc%23d@192.0.2.5:554/stream0",
		"rtsp://u:a%40b@192.0.2.5/live":            "rtsp://u:a%40b@192.0.2.5/live",
		"rtsp://u:50%@192.0.2.5/live":              "rtsp://u:50%25@192.0.2.5/live",
		"rtsp://u:p@192.0.2.5/live#exec":           "rtsp://u:p@192.0.2.5/live",
	} {
		u, err := parseRTSPURL(raw)
		if err != nil {
			t.Errorf("%q: %v", raw, err)
		} else if u.String() != want {
			t.Errorf("%q = %q, want %q", raw, u, want)
		}
	}
	for _, raw := range []string{"", "192.0.2.5/stream0", "http://u:secret@192.0.2.5/", "exec:secret", "rtsp://u:secret@", "rtsp://u:secret@192.0.2.5:port/"} {
		if u, err := parseRTSPURL(raw); err == nil {
			t.Errorf("%q = %q, want an error", raw, u)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: the error has the password: %v", raw, err)
		}
	}
}

func newRTSPCamera(t *testing.T, mgr *Manager, raw string) *Camera {
	t.Helper()
	mgr.cfg.CamOverrides["COOP"] = config.CamOverride{RTSPURL: &raw}
	cam := NewCamera(wyzeapi.CameraInfo{Name: "coop", Model: "WYZE_CAKP2JFUS", MAC: "80482CAE6401", LanIP: "192.0.2.5", P2PID: "UID1", ENR: "enr"}, "hd", true, false)
	mgr.applyRTSP(cam)
	mgr.cameras["coop"] = cam
	return cam
}

func TestRegisterStreamRTSP(t *testing.T) {
	rec, client := newStreamRecorder(t)
	mgr, _ := newTestManager(t)
	on := true
	cam := newRTSPCamera(t, mgr, "rtsp://u:p@192.0.2.5:554/stream0")
	ov := mgr.cfg.CamOverrides["COOP"]
	ov.Substream = &on
	mgr.cfg.CamOverrides["COOP"] = ov

	put := func() map[string]string {
		mgr.registerStream(context.Background(), client, cam)
		rec.mu.Lock()
		defer rec.mu.Unlock()
		out := map[string]string{}
		for k, v := range rec.put {
			out[k] = v
		}
		return out
	}
	got := put()
	if got["coop"] != "rtsp://u:p@192.0.2.5:554/stream0#backchannel=0"+stallParam {
		t.Errorf("coop = %q", got["coop"])
	}
	if got["coop_sub"] != "rtsp://u:p@192.0.2.5:554/stream1#backchannel=0" {
		t.Errorf("coop_sub = %q", got["coop_sub"])
	}
	if !strings.HasPrefix(got["coop_tutk"], "wyze://192.0.2.5?") {
		t.Errorf("coop_tutk = %q, want the TUTK URL", got["coop_tutk"])
	}
	if s := mgr.ControlStream("coop"); s != "coop_tutk" {
		t.Errorf("ControlStream = %q", s)
	}
	if !cam.UsesTUTK() || !cam.Snapshot().RTSP || !mgr.TakesQuality(cam) {
		t.Error("want TUTK commands, RTSP video and a quality setting")
	}

	cam.SetQuality("sd")
	if got := put()["coop"]; got != "rtsp://u:p@192.0.2.5:554/stream1#backchannel=0"+stallParam {
		t.Errorf("sd = %q", got)
	}
	cam.SetAudioOn(false)
	if got := put()["coop"]; !strings.HasPrefix(got, "wyze://") || !strings.Contains(got, "audio=false") {
		t.Errorf("without audio = %q, want TUTK", got)
	}
	if mgr.ControlStream("coop") != "coop" || mgr.LightStream("coop") != "" {
		t.Error("want no command stream without RTSP")
	}
}

func TestRTSPWithoutSDStream(t *testing.T) {
	mgr, _ := newTestManager(t)
	on := true
	cam := newRTSPCamera(t, mgr, "rtsp://u:p@192.0.2.5/live")
	ov := mgr.cfg.CamOverrides["COOP"]
	ov.Substream = &on
	mgr.cfg.CamOverrides["COOP"] = ov
	if src := mgr.substreamSource(cam); src != "" {
		t.Errorf("substream = %q, want none", src)
	}
	if mgr.TakesQuality(cam) {
		t.Error("quality setting for a server with one stream")
	}
}

func TestRTSPURLIgnored(t *testing.T) {
	mgr, _ := newTestManager(t)
	cam := newRTSPCamera(t, mgr, "http://u:p@192.0.2.5/")
	if _, protocol := mgr.streamSourceFor(cam); protocol != "tutk" {
		t.Errorf("protocol = %q, want tutk", protocol)
	}
	if s := mgr.ControlStream("coop"); s != "coop" {
		t.Errorf("ControlStream = %q", s)
	}
}

func TestRTSPFallback(t *testing.T) {
	mgr, _ := newTestManager(t)
	mgr.cfg.TUTKFallbackThreshold = 3
	var moves []string
	mgr.OnProtocolFallback(func(_, from, to string, _ int) { moves = append(moves, from+">"+to) })
	cam := newRTSPCamera(t, mgr, "rtsp://u:p@192.0.2.5:554/stream0")

	for i := 1; i <= 3; i++ {
		if left := mgr.recordRouteFailure(cam, "rtsp"); left != (i == 3) {
			t.Fatalf("failure %d: left = %v", i, left)
		}
	}
	if _, protocol := mgr.streamSourceFor(cam); protocol != "tutk" || cam.TUTKFailStreak() != 0 || cam.ForceWebRTC() {
		t.Errorf("protocol %q, streak %d, forced %v", protocol, cam.TUTKFailStreak(), cam.ForceWebRTC())
	}

	mgr.RestartStream(context.Background(), "coop")
	if _, protocol := mgr.streamSourceFor(cam); protocol != "rtsp" {
		t.Errorf("after a reconnect: %q, want rtsp", protocol)
	}
	if got := strings.Join(moves, " "); got != "rtsp>tutk tutk>rtsp" {
		t.Errorf("moves = %q", got)
	}
}

// One refused login is enough, also with the fallback off for TUTK: the
// camera closes every connection after some of them.
func TestRTSPLoginRefused(t *testing.T) {
	mgr, _ := newTestManager(t)
	cam := newRTSPCamera(t, mgr, "rtsp://u:p@192.0.2.5:554/stream0")
	mgr.RecordStreamError(context.Background(), "coop", "wrong user/pass")
	if _, protocol := mgr.streamSourceFor(cam); protocol != "tutk" {
		t.Errorf("protocol = %q, want tutk", protocol)
	}
	if !ConnectError("streams: wrong user/pass") {
		t.Error("a refused login is a failed dial")
	}
}
