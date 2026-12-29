package webui

import (
	"net/http"
	"strings"
	"testing"
)

func TestStraightenButton(t *testing.T) {
	srv, _ := ptzServer(t, false)
	injectCam(srv, "front_door", "GW_BE1")
	injectCam(srv, "yard", "WYZE_CAKP2JFUS")

	page := func(cam string) string { return get(srv.handleCameraPage, "/camera/"+cam).Body.String() }
	const player = `data-curve="-0.7071,0.5"`
	if body := page("yard"); strings.Contains(body, "data-curve") || strings.Contains(body, "straighten-btn") {
		t.Error("a camera with no lens correction has the button")
	}
	if body := page("front_door"); !strings.Contains(body, player+" straighten src=") || !strings.Contains(body, `aria-pressed="true"`) {
		t.Error("the picture is not flat by default")
	}
	if body := get(srv.handleIndex, "/").Body.String(); !strings.Contains(body, player+" straighten src=") {
		t.Error("the tile is not flat by default")
	}

	if w := postOption(srv, "front_door", `{"option":"straighten","value":"off"}`); w.Code != http.StatusOK {
		t.Fatalf("off: %d %s", w.Code, w.Body)
	}
	if body := page("front_door"); !strings.Contains(body, player+" src=") || !strings.Contains(body, `aria-pressed="false"`) {
		t.Error("the page does not show the saved choice")
	}
	if body := get(srv.handleIndex, "/").Body.String(); !strings.Contains(body, player+" src=") {
		t.Error("the tile does not show the saved choice")
	}
}

func TestQualityButtonsOnlyWhereTheyWork(t *testing.T) {
	srv, _ := ptzServer(t, false)
	for model, want := range map[string]bool{"WYZE_CAKP2JFUS": true, "GW_BE1": false, "AN_RDB1": false, "HL_PAN4": false} {
		name := strings.ToLower(model)
		injectCam(srv, name, model)
		if got := strings.Contains(get(srv.handleCameraPage, "/camera/"+name).Body.String(), "setQuality("); got != want {
			t.Errorf("%s: HD / SD buttons = %v, want %v", model, got, want)
		}
	}
}

func TestFullScreenButtonOnEveryCamera(t *testing.T) {
	srv, _ := ptzServer(t, false)
	for _, model := range []string{"WYZE_CAKP2JFUS", "GW_BE1", "HL_BC", "HL_PAN4", "GW_DUO"} {
		name := strings.ToLower(model)
		injectCam(srv, name, model)
		if n := strings.Count(get(srv.handleCameraPage, "/camera/"+name).Body.String(), `class="full-btn"`); n != 1 {
			t.Errorf("%s: %d Full screen buttons, want 1", model, n)
		}
	}
}
