package proc

import (
	"sync"
	"time"
)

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
}

// Tracker holds a sidecar's Status. The zero value is ready to use and
// safe for concurrent use.
type Tracker struct {
	mu       sync.Mutex
	s        Status
	onChange func(Status)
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
