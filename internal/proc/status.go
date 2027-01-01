package proc

import (
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// StopGrace is the time that Stop gives a child between SIGTERM and
// SIGKILL.
const StopGrace = 3 * time.Second

// Status is a sidecar's health, as its supervisor sees it.
type Status struct {
	Healthy bool `json:"healthy"`
	// Problem says why the sidecar is not healthy.
	Problem string `json:"problem,omitempty"`
	// Restarts counts restarts after an exit or a kill, since the
	// bridge started.
	Restarts          int       `json:"restarts"`
	LastRestartReason string    `json:"last_restart_reason,omitempty"`
	LastRestartAt     time.Time `json:"last_restart_at,omitzero"`
	// Panics counts the panics the sidecar recovered, over all its
	// runs since the bridge started. Only gwell-proxy reports them.
	Panics safe.Stats `json:"panics"`
}

// Tracker holds a sidecar's Status. The zero value is ready to use and
// safe for concurrent use.
type Tracker struct {
	mu        sync.Mutex
	s         Status
	runBase   uint64     // Panics.Count of the runs before this one
	baseNames safe.Names // per-name counts of the runs before this one
	runNames  safe.Names // per-name counts of this run
	onChange  func(Status)
}

// SetRunPanics records the panic counts the current run reports: the
// totals and the count of each goroutine name.
func (t *Tracker) SetRunPanics(run safe.Stats, names safe.Names) {
	t.update(func(s *Status) {
		s.Panics.Count = t.runBase + run.Count
		if run.Count > 0 {
			s.Panics.Last, s.Panics.LastAt = run.Last, run.LastAt
		}
		t.runNames = names
	})
}

// PanicsByName returns the recovered panic count of each goroutine
// name, over all runs.
func (t *Tracker) PanicsByName() map[string]uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	all := t.baseNames.Clone()
	all.Merge(t.runNames)
	return all.Counts()
}

// Status returns the current status.
func (t *Tracker) Status() Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.s
}

// OnChange registers fn to run, outside the lock, after each change.
func (t *Tracker) OnChange(fn func(Status)) {
	t.mu.Lock()
	t.onChange = fn
	t.mu.Unlock()
}

// Up records that the sidecar answers.
func (t *Tracker) Up() {
	t.update(func(s *Status) {
		s.Healthy = true
		s.Problem = ""
	})
}

// Down records a problem that has not caused a restart yet.
func (t *Tracker) Down(problem string) {
	t.update(func(s *Status) {
		s.Healthy = false
		s.Problem = problem
	})
}

// Restarting records that the sidecar exited or was killed and that
// its supervisor starts it again.
func (t *Tracker) Restarting(reason string) {
	t.update(func(s *Status) {
		s.Healthy = false
		s.Problem = reason
		s.Restarts++
		// The next run counts from zero.
		t.runBase = s.Panics.Count
		t.baseNames.Merge(t.runNames)
		t.runNames = safe.Names{}
		s.LastRestartReason = reason
		s.LastRestartAt = time.Now().UTC()
	})
}

func (t *Tracker) update(f func(*Status)) {
	t.mu.Lock()
	old := t.s
	f(&t.s)
	cur, fn := t.s, t.onChange
	t.mu.Unlock()
	if fn != nil && cur != old {
		fn(cur)
	}
}
