package webui

import (
	"errors"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

var (
	errSnapshotPanic = errors.New("snapshot panicked")
	errSettingPanic  = errors.New("setting panicked")
)

// PanicSummary is the recovered panic counts of one process.
type PanicSummary struct {
	safe.Stats
	ByName map[string]uint64 `json:"by_name,omitempty"`
}

// SetGwellPanics sets where the metrics get gwell-proxy's recovered
// panic counts. Not set: the metrics show none for gwell-proxy.
func (s *Server) SetGwellPanics(fn func() PanicSummary) {
	s.gwellPanics.Store(&fn)
}

// panicSummaries returns the bridge's counts and, when it runs,
// gwell-proxy's.
func (s *Server) panicSummaries() (PanicSummary, *PanicSummary) {
	bridge := PanicSummary{Stats: safe.Snapshot(), ByName: safe.ByName()}
	fn := s.gwellPanics.Load()
	if fn == nil {
		return bridge, nil
	}
	g := (*fn)()
	return bridge, &g
}
