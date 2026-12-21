package proc

import (
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

func TestTracker(t *testing.T) {
	var tr Tracker
	var changes []Status
	tr.OnChange(func(s Status) { changes = append(changes, s) })

	tr.Up()
	tr.Up() // no change, no callback
	tr.Down("API not answering")
	tr.Restarting("API not answering")
	tr.Up()

	if len(changes) != 4 {
		t.Fatalf("changes = %d, want 4: %+v", len(changes), changes)
	}
	if s := changes[1]; s.Healthy || s.Problem != "API not answering" || s.Restarts != 0 {
		t.Errorf("after Down: %+v", s)
	}
	if s := changes[2]; s.Healthy || s.Restarts != 1 || s.LastRestartReason != "API not answering" || s.LastRestartAt.IsZero() {
		t.Errorf("after Restarting: %+v", s)
	}
	s := tr.Status()
	if !s.Healthy || s.Problem != "" || s.Restarts != 1 || s.LastRestartReason != "API not answering" {
		t.Errorf("final: %+v", s)
	}
}

func TestTrackerPanicsAcrossRestarts(t *testing.T) {
	var tr Tracker
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	tr.SetRunPanics(safe.Stats{Count: 2, Last: "cam session", LastAt: at}, names("cam session", 2))
	tr.Restarting("exited")
	tr.SetRunPanics(safe.Stats{}, safe.Names{}) // a new run reports from zero
	if s := tr.Status().Panics; s.Count != 2 || s.Last != "cam session" || !s.LastAt.Equal(at) {
		t.Fatalf("after restart: %+v", s)
	}
	tr.SetRunPanics(safe.Stats{Count: 1, Last: "kcp update", LastAt: at.Add(time.Minute)}, names("kcp update", 1))
	if s := tr.Status().Panics; s.Count != 3 || s.Last != "kcp update" {
		t.Fatalf("second run: %+v", s)
	}
}

func TestTrackerPanicsByName(t *testing.T) {
	var tr Tracker
	tr.SetRunPanics(safe.Stats{Count: 2}, names("a", 2))
	tr.Restarting("exited")
	tr.SetRunPanics(safe.Stats{Count: 2}, names("a", 1, "b", 1))
	got := tr.PanicsByName()
	if got["a"] != 3 || got["b"] != 1 || len(got) != 2 {
		t.Fatalf("PanicsByName() = %v", got)
	}
}

// names builds a safe.Names from name, count pairs.
func names(kv ...any) safe.Names {
	var ns safe.Names
	at := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	for i := 0; i < len(kv); i += 2 {
		ns.Add(kv[i].(string), uint64(kv[i+1].(int)), at)
	}
	return ns
}
