package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// TestHandlePrometheus_BasicMetricsPresent renders /metrics.prom and
// checks every expected metric family is emitted with the proper
// HELP + TYPE preambles and a numeric line.
func TestHandlePrometheus_BasicMetricsPresent(t *testing.T) {
	srv, _ := testServer(t)

	req := httptest.NewRequest("GET", "/metrics.prom", nil)
	w := httptest.NewRecorder()
	srv.handlePrometheus(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content-type = %q, want text/plain*", ct)
	}

	body := w.Body.String()
	mustHave := []string{
		"# HELP wyze_bridge_uptime_seconds",
		"# TYPE wyze_bridge_uptime_seconds gauge",
		"wyze_bridge_uptime_seconds ",
		"# HELP wyze_bridge_cameras_total",
		"# TYPE wyze_bridge_cameras_total gauge",
		"wyze_bridge_cameras_total ",
	}
	for _, want := range mustHave {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in prometheus output\n--- body ---\n%s", want, body)
		}
	}
}

// TestHandlePrometheus_LabelEscaping makes sure label values from
// camera names with special characters don't break the line format.
// The fmtLabels helper should quote/escape any quote characters.
func TestHandlePrometheus_LabelEscaping(t *testing.T) {
	labels := map[string]string{
		"camera": `front"door`,
		"state":  "streaming",
	}
	got := fmtLabels(labels)
	if !strings.Contains(got, `\"`) {
		t.Errorf("fmtLabels did not escape embedded quote: %q", got)
	}
	if !strings.HasPrefix(got, "{") || !strings.HasSuffix(got, "}") {
		t.Errorf("fmtLabels not wrapped in braces: %q", got)
	}
}

func TestHandlePrometheus_Panics(t *testing.T) {
	srv, _ := testServer(t)
	srv.SetGwellPanics(func() PanicSummary {
		return PanicSummary{
			Stats:  safe.Stats{Count: 3, Last: "[AABB] kcp update"},
			ByName: map[string]uint64{"[AABB] kcp update": 2, "gwell detect": 1},
		}
	})
	w := httptest.NewRecorder()
	srv.handlePrometheus(w, httptest.NewRequest("GET", "/metrics.prom", nil))
	body := w.Body.String()
	for _, want := range []string{
		"# TYPE wyze_bridge_panics_recovered_total counter",
		`wyze_bridge_panics_recovered_total{process="bridge"} `,
		`wyze_bridge_panics_recovered_total{process="gwell-proxy"} 3`,
		`wyze_bridge_panics_recovered_by_goroutine_total{goroutine="[AABB] kcp update",process="gwell-proxy"} 2`,
		`wyze_bridge_panics_recovered_by_goroutine_total{goroutine="gwell detect",process="gwell-proxy"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q\n--- body ---\n%s", want, body)
		}
	}
}
