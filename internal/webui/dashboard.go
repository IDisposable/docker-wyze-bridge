package webui

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/hacore"
	"github.com/IDisposable/docker-wyze-bridge/internal/mqtt"
)

// SetStreamCameras gives the dashboard the HA stream cameras the
// bridge made (HA_STREAM_CAMERAS). nil means none.
func (s *Server) SetStreamCameras(m *hacore.StreamCameras) { s.streamCams = m }

// supervisorURL is a var so tests can point it at a fake Supervisor.
var supervisorURL = "http://supervisor"

// handleDashboardYAML emits a ready-to-paste Home Assistant Lovelace
// dashboard that references the MQTT discovery entities the bridge
// publishes. Users paste it into HA's raw dashboard editor.
//
// In the add-on, entity IDs come from HA's entity registry, so renamed
// entities and IDs that HA made from names match. Elsewhere, and when
// the registry has no entry, they come from mqtt.EntityID, the same
// function that sets default_entity_id in discovery.
func (s *Server) handleDashboardYAML(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="wyze_bridge_dashboard.yaml"`)

	var registry haEntityIDs
	if token := os.Getenv("SUPERVISOR_TOKEN"); s.cfg != nil && s.cfg.HAAddon && token != "" {
		ids, err := fetchEntityIDs(r.Context(), &hacore.Client{BaseURL: supervisorURL + "/core", Token: token})
		if err != nil {
			s.log.Warn().Err(err).Msg("dashboard: HA entity registry read failed; using default entity IDs")
		}
		registry = ids
	}
	entityID := func(domain, uniqueID string) string {
		if id, ok := registry[haEntityKey(domain, uniqueID)]; ok {
			return id
		}
		return mqtt.EntityID(domain, uniqueID)
	}

	var b strings.Builder
	fmt.Fprintln(&b, "# Home Assistant Lovelace dashboard for docker-wyze-bridge")
	fmt.Fprintln(&b, "# Generated dynamically based on currently-discovered cameras.")
	fmt.Fprintln(&b, "# Paste all of this into a dashboard's Raw configuration editor")
	fmt.Fprintln(&b, "# (edit the dashboard, then use the three-dot menu).")
	if registry == nil {
		fmt.Fprintln(&b, "# Entity IDs are the ones the bridge asks HA for. HA keeps the IDs of")
		fmt.Fprintln(&b, "# entities it registered before; if yours differ, change them below.")
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "title: Wyze Bridge")
	fmt.Fprintln(&b, "views:")
	fmt.Fprintln(&b, "  - title: Cameras")
	fmt.Fprintln(&b, "    path: cameras")
	fmt.Fprintln(&b, "    icon: mdi:cctv")
	fmt.Fprintln(&b, "    cards:")

	fmt.Fprintln(&b, "      - type: glance")
	fmt.Fprintln(&b, "        title: Bridge Status")
	fmt.Fprintln(&b, "        state_color: true")
	fmt.Fprintln(&b, "        entities:")
	for _, e := range []struct{ uid, name string }{
		{"wyze_bridge_cam_count", "Cameras"},
		{"wyze_bridge_streaming", "Streaming"},
		{"wyze_bridge_err_count", "Errored"},
		{"wyze_bridge_cfg_err", "Config"},
		{"wyze_bridge_rec_bytes", "Storage"},
		{"wyze_bridge_uptime", "Uptime"},
	} {
		fmt.Fprintf(&b, "          - entity: %s\n", entityID("sensor", e.uid))
		fmt.Fprintf(&b, "            name: %s\n", e.name)
	}

	// card shows the picture of id, which is a camera or one lens, with the
	// controls of the camera.
	card := func(title, id, mac string) {
		fmt.Fprintln(&b, "      - type: picture-glance")
		fmt.Fprintf(&b, "        title: %s\n", yamlQuote(title))
		// A generic stream camera plays live; the MQTT camera has stills only.
		if live, ok := registry[haEntityKey("camera", s.streamCams.EntryID(id))]; ok {
			fmt.Fprintf(&b, "        camera_image: %s\n", live)
			fmt.Fprintln(&b, "        camera_view: live")
		} else {
			fmt.Fprintf(&b, "        camera_image: %s\n", entityID("camera", "wyze_"+id))
		}
		uid := "wyze_" + mac
		fmt.Fprintln(&b, "        show_state: false")
		fmt.Fprintln(&b, "        entities:")
		fmt.Fprintf(&b, "          - entity: %s\n", entityID("switch", uid+"_recording"))
		fmt.Fprintln(&b, "            icon: mdi:record-rec")
		fmt.Fprintf(&b, "          - entity: %s\n", entityID("switch", uid+"_audio"))
		fmt.Fprintf(&b, "          - entity: %s\n", entityID("select", uid+"_quality"))
	}
	for _, cam := range s.camMgr.Cameras() {
		info := cam.GetInfo()
		lenses := s.camMgr.Lenses(cam)
		for _, l := range lenses {
			card(cmp.Or(info.Nickname, cam.Name())+l.Suffix, mqtt.LensID(info.MAC, l), info.MAC)
		}
		if len(lenses) == 0 {
			card(cmp.Or(info.Nickname, cam.Name()), info.MAC, info.MAC)
		}
	}

	fmt.Fprintln(&b, "      - type: markdown")
	fmt.Fprintln(&b, "        title: Diagnostics")
	fmt.Fprintln(&b, "        content: |")
	if s.cfg != nil && s.cfg.HAAddon {
		if slug := s.addon.get(r.Context()); slug != "" {
			fmt.Fprintf(&b, "          - [Bridge WebUI](/app/%s)\n", slug)
		} else {
			fmt.Fprintln(&b, "          - Open the Wyze Bridge add-on, then Open Web UI.")
		}
	} else {
		base := "http://" + r.Host
		fmt.Fprintf(&b, "          - [Metrics page](%s/metrics)\n", base)
		fmt.Fprintf(&b, "          - [Prometheus export](%s/metrics.prom)\n", base)
		fmt.Fprintf(&b, "          - [Health JSON](%s/api/health)\n", base)
	}

	_, _ = w.Write([]byte(b.String()))
}

// addonSlug is the add-on's full slug (repository prefix included), as
// the Supervisor gives it. HA's frontend opens the add-on's ingress
// panel at /app/<slug>. Only a lookup that worked is kept.
type addonSlug struct {
	mu   sync.Mutex
	slug string
}

func (a *addonSlug) get(ctx context.Context) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.slug != "" {
		return a.slug
	}
	token := os.Getenv("SUPERVISOR_TOKEN")
	if token == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, supervisorURL+"/addons/self/info", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var body struct {
		Data struct {
			Slug string `json:"slug"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&body) != nil {
		return ""
	}
	a.slug = body.Data.Slug
	return a.slug
}

// yamlQuote returns a YAML-safe double-quoted string when the input
// contains characters that would otherwise need escaping (quotes,
// colons, leading indicators). For plain alphanumeric strings it
// returns the input unchanged.
func yamlQuote(s string) string {
	needs := false
	for _, r := range s {
		switch r {
		case '"', '\'', ':', '{', '}', '[', ']', ',', '&', '*', '#', '?', '|', '<', '>', '=', '!', '%', '@', '`':
			needs = true
		}
		if needs {
			break
		}
	}
	if !needs && s != "" {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		if r == '"' || r == '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String()
}
