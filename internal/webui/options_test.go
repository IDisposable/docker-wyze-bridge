package webui

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
)

func postOption(srv *Server, cam, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("POST", "/api/cameras/"+cam+"/option", strings.NewReader(body)))
	return w
}

// A user turns on "Play by itself" for a doorbell that is on wires.
func TestOptionPlaysAWiredDoorbell(t *testing.T) {
	srv, _ := ptzServer(t, false)
	injectCam(srv, "front_door", "GW_BE1")
	if body := get(srv.handleIndex, "/").Body.String(); !strings.Contains(body, `class="play-btn"`) {
		t.Fatal("the tile of a battery model has no Play button")
	}

	w := postOption(srv, "front_door", `{"option":"auto_wake","value":"on"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"auto_wake":"on"`) {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	if body := get(srv.handleIndex, "/").Body.String(); strings.Contains(body, `class="play-btn"`) || strings.Contains(body, "data-manual") {
		t.Error("the tile waits for Play")
	}
	page := get(srv.handleCameraPage, "/camera/front_door").Body.String()
	if !strings.Contains(page, `class="act-btn active" data-cam="front_door" data-action="option" data-body='{"option":"auto_wake","value":"on"}'`) {
		t.Error("the page does not show the saved choice")
	}

	if w := postOption(srv, "front_door", `{"option":"auto_wake","value":""}`); w.Code != http.StatusOK {
		t.Fatalf("default: %d %s", w.Code, w.Body)
	}
	if body := get(srv.handleIndex, "/").Body.String(); !strings.Contains(body, `class="play-btn"`) {
		t.Error("the default does not bring back the Play button")
	}
	for _, body := range []string{`{"option":"auto_wake","value":"maybe"}`, `{"option":"rtsp_url","value":"x"}`, `{`} {
		if w := postOption(srv, "front_door", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, w.Code)
		}
	}
}

func TestOptionDefaultsAreNamed(t *testing.T) {
	srv, _ := testServer(t)
	srv.cfg.SnapshotInterval = 60
	srv.cfg.SubstreamWidth = 640
	off := false
	srv.cfg.CamOverrides = map[string]config.CamOverride{"BELL": {Audio: &off}}
	labels := func(name, model string) map[string]string {
		t.Helper()
		injectCam(srv, name, model)
		cam := srv.camMgr.GetCamera(name)
		out := map[string]string{}
		for _, o := range srv.bridgeOptions(cam, cam.Snapshot()) {
			if o.Choices[0].Value != "" {
				t.Errorf("%s: the first choice of %s is %q", model, o.Name, o.Choices[0].Value)
			}
			out[o.Name] = o.Choices[0].Label
		}
		return out
	}
	check := func(when string, got, want map[string]string) {
		t.Helper()
		if !maps.Equal(got, want) {
			t.Errorf("%s: %v\nwant %v", when, got, want)
		}
	}
	bell := map[string]string{
		"auto_wake": "Default (Off)", "snapshot": "Default (as Play by itself)", "audio": "Default (Off)",
		"record": "Default (Off)", "substream": "Default (640 wide)",
	}
	check("battery camera", labels("bell", "ME_DB1"), bell)
	// The label is what Default gives, not the saved choice.
	for _, option := range []string{"auto_wake", "audio", "record"} {
		if w := postOption(srv, "bell", `{"option":"`+option+`","value":"on"}`); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", option, w.Code, w.Body)
		}
	}
	check("with saved choices", labels("bell", "ME_DB1"), bell)

	srv.cfg.SnapshotCameras = []string{"Bell"}
	srv.cfg.SubstreamWidth, srv.cfg.Substream = 0, true
	pan := labels("pan", "HL_PAN3")
	if pan["snapshot"] != "Default (Off)" || pan["substream"] != "Default (SD)" || pan["ptz_invert"] != "Default (Follow)" || pan["auto_wake"] != "Default (On)" {
		t.Errorf("Pan v3: %v", pan)
	}
	if og := labels("og", "GW_GC1"); og["substream"] != "Default (Off)" || og["audio"] != "Default (On)" {
		t.Errorf("OG: %v", og)
	}
}

// The Audio button below the video saves the same choice as the Bridge tab.
func TestAudioButtonSavesTheOption(t *testing.T) {
	srv, _ := testServer(t)
	injectCam(srv, "v4", "HL_CAM4")
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest("POST", "/api/cameras/v4/audio", strings.NewReader(`{"enabled":false}`)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"option_audio":"off"`) {
		t.Fatalf("button: %d %s", w.Code, w.Body)
	}
	cam := srv.camMgr.GetCamera("v4")
	if srv.camMgr.SavedOptions(cam)["audio"] != "off" || cam.GetAudioOn() {
		t.Error("the choice is not saved")
	}
	srv.cfg.Audio = true
	if w := postOption(srv, "v4", `{"option":"audio","value":""}`); !strings.Contains(w.Body.String(), `"audio":"on"`) || !cam.GetAudioOn() {
		t.Errorf("default: %s", w.Body)
	}
}

func TestBridgeTab(t *testing.T) {
	srv, _ := testServer(t)
	for _, tt := range []struct {
		name, model string
		has, not    []string
	}{
		{"v4", "HL_CAM4", []string{"auto_wake", "record", "substream"}, []string{"split_lenses", "ptz_invert"}},
		{"pan", "HL_PAN3", []string{"ptz_invert"}, []string{"split_lenses"}},
		{"duo", "GW_DUO", []string{"split_lenses"}, []string{"ptz_invert", `substream","value":"sd`}},
	} {
		injectCam(srv, tt.name, tt.model)
		page := get(srv.handleCameraPage, "/camera/"+tt.name).Body.String()
		if !strings.Contains(page, ">Bridge</button>") {
			t.Errorf("%s: no Bridge tab", tt.model)
		}
		for _, option := range tt.has {
			if !strings.Contains(page, `{"option":"`+option) {
				t.Errorf("%s: no %s", tt.model, option)
			}
		}
		for _, option := range tt.not {
			if strings.Contains(page, `{"option":"`+option) {
				t.Errorf("%s: has %s", tt.model, option)
			}
		}
	}

	srv.cfg.Go2RTCURL = "http://nvr:1984"
	page := get(srv.handleCameraPage, "/camera/duo").Body.String()
	for _, option := range []string{"record", "substream", "split_lenses"} {
		if strings.Contains(page, `{"option":"`+option) {
			t.Errorf("external go2rtc: has %s", option)
		}
	}
}
