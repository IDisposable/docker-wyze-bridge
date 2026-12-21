package webui

import (
	"net/http"
	"strings"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// Sidecar is a child process the WebUI can restart, the same one MQTT
// bridge/<name>/restart restarts.
type Sidecar struct {
	Name    string // URL and MQTT part, e.g. "gwell_proxy"
	Label   string // button text, e.g. "gwell-proxy"
	Restart func() error
}

// AddSidecar adds a sidecar to the metrics page and to
// POST /api/sidecars/<name>/restart. Safe after Start.
func (s *Server) AddSidecar(sc Sidecar) {
	s.sidecarMu.Lock()
	defer s.sidecarMu.Unlock()
	s.sidecars = append(s.sidecars, sc)
}

func (s *Server) sidecarList() []Sidecar {
	s.sidecarMu.Lock()
	defer s.sidecarMu.Unlock()
	return append([]Sidecar(nil), s.sidecars...)
}

// handleAPISidecar serves POST /api/sidecars/<name>/restart. The
// restart runs after the reply, because go2rtc's restart drops the
// streams the page plays.
func (s *Server) handleAPISidecar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	name, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/sidecars/"), "/")
	if action != "restart" {
		writeJSONError(w, http.StatusNotFound, "unknown sidecar action")
		return
	}
	for _, sc := range s.sidecarList() {
		if sc.Name != name {
			continue
		}
		s.recordCommand("", sc.Label+" restart requested")
		safe.Go(safe.Name{"restart", sc.Name}, func() {
			if err := sc.Restart(); err != nil {
				s.log.Warn().Err(err).Str("sidecar", sc.Name).Msg("sidecar restart failed")
			}
		})
		writeJSON(w, map[string]string{"status": "ok", "sidecar": sc.Name})
		return
	}
	writeJSONError(w, http.StatusNotFound, "unknown sidecar: "+name)
}
