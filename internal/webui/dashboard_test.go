package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/hacore"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// TestHandleDashboardYAML_Smoke checks the cards and that each entity
// ID is the one discovery asks for with default_entity_id.
func TestHandleDashboardYAML_Smoke(t *testing.T) {
	srv, _ := testServer(t)
	srv.camMgr.InjectCamera("basement", camera.NewCamera(wyzeapi.CameraInfo{
		Name: "basement", Nickname: "Basement Camera", Model: "GW_GC1", MAC: "GW_GC1_80482C8E1563",
	}, "hd", true, false))

	req := httptest.NewRequest("GET", "http://nas.lan:5080/dashboard.yaml", nil)
	w := httptest.NewRecorder()
	srv.handleDashboardYAML(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	mustHave := []string{
		"title: Wyze Bridge",
		"type: glance",
		"entity: sensor.wyze_bridge_cam_count",
		"entity: sensor.wyze_bridge_streaming",
		"entity: sensor.wyze_bridge_rec_bytes",
		"title: Basement Camera",
		"camera_image: camera.wyze_gw_gc1_80482c8e1563",
		"entity: switch.wyze_gw_gc1_80482c8e1563_recording",
		"entity: switch.wyze_gw_gc1_80482c8e1563_audio",
		"entity: select.wyze_gw_gc1_80482c8e1563_quality",
		"type: markdown",
		"[Metrics page](http://nas.lan:5080/metrics)",
	}
	for _, want := range mustHave {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in dashboard yaml\n--- body ---\n%s", want, body)
		}
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/yaml") {
		t.Errorf("content-type = %q, want application/yaml", ct)
	}
}

// In the add-on, entity IDs come from HA's entity registry and the
// Diagnostics link opens the ingress panel by the Supervisor's slug.
func TestHandleDashboardYAML_Addon(t *testing.T) {
	sup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/addons/self/info":
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"result":"ok","data":{"slug":"a1b2c3d4_wyze_bridge"}}`))
		case "/core/websocket":
			fakeHACore(t, w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(sup.Close)
	old := supervisorURL
	supervisorURL = sup.URL
	t.Cleanup(func() { supervisorURL = old })
	t.Setenv("SUPERVISOR_TOKEN", "tok")

	srv, _ := testServer(t)
	srv.cfg.HAAddon = true
	srv.camMgr.InjectCamera("basement", camera.NewCamera(wyzeapi.CameraInfo{
		Name: "basement", Nickname: "Basement Camera", MAC: "AABBCCDDEEFF",
	}, "hd", true, false))
	srv.camMgr.InjectCamera("garage", camera.NewCamera(wyzeapi.CameraInfo{
		Name: "garage", Nickname: "Garage", MAC: "112233445566",
	}, "hd", true, false))
	srv.SetStreamCameras(hacore.NewStreamCameras(nil, nil, map[string]string{"112233445566": "entry1"}, nil, zerolog.Nop()))

	w := httptest.NewRecorder()
	srv.handleDashboardYAML(w, httptest.NewRequest("GET", "/dashboard.yaml", nil))
	body := w.Body.String()
	if n := strings.Count(body, "camera_view: live"); n != 1 {
		t.Errorf("camera_view: live appears %d times, want 1 (garage only)", n)
	}
	for _, want := range []string{
		"[Bridge WebUI](/app/a1b2c3d4_wyze_bridge)",
		"camera_image: camera.basement_camera_basement_camera",
		"camera_image: camera.wyze_112233445566_live\n        camera_view: live",
		"entity: sensor.wyze_bridge_bridge_cameras",
		// Not in the fake registry: falls back to the default ID.
		"entity: switch.wyze_aabbccddeeff_audio",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q\n--- body ---\n%s", want, body)
		}
	}
	for _, bad := range []string{"/metrics", "change them below", "switch.other_camera_audio"} {
		if strings.Contains(body, bad) {
			t.Errorf("unexpected %q\n--- body ---\n%s", bad, body)
		}
	}
}

// fakeHACore answers the HA Core websocket auth and one
// config/entity_registry/list with name-based IDs.
func fakeHACore(t *testing.T, w http.ResponseWriter, r *http.Request) {
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		t.Errorf("upgrade: %v", err)
		return
	}
	defer conn.Close()
	_ = conn.WriteJSON(map[string]string{"type": "auth_required"})
	var auth map[string]any
	if conn.ReadJSON(&auth) != nil || auth["access_token"] != "tok" {
		_ = conn.WriteJSON(map[string]string{"type": "auth_invalid"})
		return
	}
	_ = conn.WriteJSON(map[string]string{"type": "auth_ok"})
	var cmd map[string]any
	if conn.ReadJSON(&cmd) != nil || cmd["type"] != "config/entity_registry/list" {
		return
	}
	_ = conn.WriteJSON(map[string]any{
		"id": cmd["id"], "type": "result", "success": true,
		"result": []map[string]string{
			{"entity_id": "camera.basement_camera_basement_camera", "platform": "mqtt", "unique_id": "wyze_AABBCCDDEEFF"},
			{"entity_id": "sensor.wyze_bridge_bridge_cameras", "platform": "mqtt", "unique_id": "wyze_bridge_cam_count"},
			{"entity_id": "camera.wyze_112233445566_live", "platform": "generic", "unique_id": "entry1"},
			// Other platform, same unique_id: ignored.
			{"entity_id": "switch.other_camera_audio", "platform": "other", "unique_id": "wyze_AABBCCDDEEFF_audio"},
		},
	})
}

// TestYAMLQuote covers the few characters that need explicit
// double-quoting in a YAML scalar (the rest pass through unchanged).
func TestYAMLQuote(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain", "plain"},
		{"has space", "has space"}, // space alone isn't a special char
		{"colon: here", `"colon: here"`},
		{`with"quote`, `"with\"quote"`},
		{"", `""`},
	}
	for _, c := range cases {
		got := yamlQuote(c.in)
		if got != c.want {
			t.Errorf("yamlQuote(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
