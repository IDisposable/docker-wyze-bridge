package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// gwell-proxy writes a status line every 10s on gwellStatusFD
// (--status-fd). The bridge kills the proxy when the lines stop, or
// when no camera with an active session has sent data for
// gwellAllDeadAfter. One live camera keeps the proxy running.
const (
	gwellStatusFD     = 3
	gwellBeatTimeout  = time.Minute
	gwellAllDeadAfter = 5 * time.Minute
	gwellWatchEvery   = 10 * time.Second
)

// gwellStatus is the part of a status line the bridge uses.
type gwellStatus struct {
	Cameras map[string]gwellCamStatus `json:"cameras"`
	Panics  safe.Stats                `json:"panics"`
	ByName  safe.Names                `json:"panics_by_name"`
}

// gwellCamStatus is one camera in a status line. ActiveSince is zero
// when no reader wants the camera and its session is stopped.
type gwellCamStatus struct {
	LastDataAt  time.Time `json:"last_data_at"`
	ActiveSince time.Time `json:"active_since"`
	LastError   string    `json:"last_error"` // why the last session gave no video
	LastErrorAt time.Time `json:"last_error_at"`
}

// gwellFailedFunc gets each new error of a camera, by its MAC.
type gwellFailedFunc func(mac, reason string, at time.Time)

// gwellWatch holds the last status line and when it came.
type gwellWatch struct {
	mu      sync.Mutex
	started time.Time
	beat    time.Time
	last    gwellStatus
	health  *proc.Tracker   // gets the panic counts; nil in tests
	failed  gwellFailedFunc // nil in tests
}

func newGwellWatch(started time.Time, health *proc.Tracker, failed gwellFailedFunc) *gwellWatch {
	return &gwellWatch{started: started, health: health, failed: failed}
}

func (w *gwellWatch) update(st gwellStatus, at time.Time) {
	w.mu.Lock()
	prev := w.last
	w.beat, w.last = at, st
	w.mu.Unlock()
	if w.health != nil {
		w.health.SetRunPanics(st.Panics, st.ByName)
	}
	if w.failed == nil {
		return
	}
	for mac, c := range st.Cameras {
		if c.LastError != "" && c.LastErrorAt.After(prev.Cameras[mac].LastErrorAt) {
			w.failed(mac, c.LastError, c.LastErrorAt)
		}
	}
}

// read parses status lines from r until EOF.
func (w *gwellWatch) read(r io.Reader, log zerolog.Logger) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		var st gwellStatus
		if err := json.Unmarshal(sc.Bytes(), &st); err != nil {
			log.Debug().Err(err).Msg("gwell-proxy status line is not JSON")
			continue
		}
		w.update(st, time.Now())
	}
}

// verdict returns why the proxy must restart, or "" when it may run.
// Only cameras with an active session count, and each is timed from
// its last data or its session start, whichever is later. A camera
// with no data at all in this run does not count: a new proxy cannot
// bring back a camera that is offline.
func (w *gwellWatch) verdict(now time.Time) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	beat := w.beat
	if beat.IsZero() {
		beat = w.started
	}
	if now.Sub(beat) > gwellBeatTimeout {
		return fmt.Sprintf("no status for %s", gwellBeatTimeout)
	}
	streamed := false
	for _, c := range w.last.Cameras {
		if c.ActiveSince.IsZero() || c.LastDataAt.IsZero() {
			continue
		}
		streamed = true
		if now.Sub(laterOf(c.LastDataAt, c.ActiveSince)) <= gwellAllDeadAfter {
			return ""
		}
	}
	if !streamed {
		return ""
	}
	return fmt.Sprintf("no video from any active camera for %s", gwellAllDeadAfter)
}

// watchGwell kills cmd when the verdict says so, and sends the reason
// on killed first. It returns when exited closes.
func watchGwell(cmd *exec.Cmd, w *gwellWatch, every time.Duration, exited <-chan struct{}, killed chan<- string, health *proc.Tracker, log zerolog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-exited:
			return
		case <-t.C:
		}
		if reason := w.verdict(time.Now()); reason != "" {
			log.Error().Str("reason", reason).Msg("gwell-proxy is stuck; killing it")
			health.Down(reason)
			select {
			case killed <- reason:
			default:
			}
			_ = proc.Stop(cmd)
			return
		}
	}
}

// gwellKilledError is the exit of a proxy that watchGwell killed.
type gwellKilledError struct{ reason string }

func (e *gwellKilledError) Error() string { return "killed: " + e.reason }

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
