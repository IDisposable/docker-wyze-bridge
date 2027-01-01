package main

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// statusEvery is the interval between status lines.
const statusEvery = 10 * time.Second

// camStats counts one camera's data over all its sessions in this run.
type camStats struct {
	lastData    atomic.Int64 // unix nano, 0 = no data yet
	lastVideo   atomic.Int64 // unix nano of the last picture, 0 = none yet
	bytes       atomic.Uint64
	activeSince atomic.Int64 // unix nano of the session loop start, 0 = no loop

	// fullDetectWait: a session that cut the detect wait gave no video, so
	// the next ones use all of it.
	fullDetectWait atomic.Bool
}

// noteSession records whether a session that ended with err needs the full
// detect wait next time.
func (s *camStats) noteSession(err error, cutWait bool, bytesIn uint64) {
	if err != nil && cutWait && bytesIn == 0 {
		s.fullDetectWait.Store(true)
	}
}

func (s *camStats) add(n int) {
	s.bytes.Add(uint64(n))
	s.lastData.Store(time.Now().UnixNano())
}

// withoutVideo is how long a session that started at started has no video. A
// camera can go on with the sound alone. A session with no picture yet counts
// from its start, and not from the wait for connectMu.
func (s *camStats) withoutVideo(started, now time.Time) time.Duration {
	last := time.Unix(0, s.lastVideo.Load())
	if last.Before(started) {
		last = started
	}
	return now.Sub(last)
}

// setActive marks the session loop as running since t, or as stopped
// for a zero t.
func (s *camStats) setActive(t time.Time) {
	if t.IsZero() {
		s.activeSince.Store(0)
		return
	}
	s.activeSince.Store(t.UnixNano())
}

var (
	statsMu sync.Mutex
	stats   = map[string]*camStats{}
)

// statsFor returns the counters for cameraID and creates them on first use.
func statsFor(cameraID string) *camStats {
	statsMu.Lock()
	defer statsMu.Unlock()
	s, ok := stats[cameraID]
	if !ok {
		s = &camStats{}
		stats[cameraID] = s
	}
	return s
}

// statusLine is one line of the status stream. The bridge reads it.
type statusLine struct {
	Cameras map[string]camStatus `json:"cameras"`
	Panics  safe.Stats           `json:"panics"` // recovered in this run
	ByName  safe.Names           `json:"panics_by_name"`
}

type camStatus struct {
	Bytes       uint64    `json:"bytes"`
	LastDataAt  time.Time `json:"last_data_at,omitzero"`
	ActiveSince time.Time `json:"active_since,omitzero"` // zero when no reader wants the camera
}

func snapshotStatus() statusLine {
	statsMu.Lock()
	ids := make([]string, 0, len(stats))
	for id := range stats {
		ids = append(ids, id)
	}
	statsMu.Unlock()
	sort.Strings(ids)

	out := statusLine{Cameras: make(map[string]camStatus, len(ids)), Panics: safe.Snapshot(), ByName: safe.NamesSnapshot()}
	for _, id := range ids {
		s := statsFor(id)
		cs := camStatus{Bytes: s.bytes.Load()}
		if ns := s.lastData.Load(); ns != 0 {
			cs.LastDataAt = time.Unix(0, ns).UTC()
		}
		if ns := s.activeSince.Load(); ns != 0 {
			cs.ActiveSince = time.Unix(0, ns).UTC()
		}
		out.Cameras[id] = cs
	}
	return out
}

// runStatus writes a status line to w at once and then every
// statusEvery, until a write fails.
func runStatus(w io.Writer) {
	enc := json.NewEncoder(w)
	t := time.NewTicker(statusEvery)
	defer t.Stop()
	for {
		if err := enc.Encode(snapshotStatus()); err != nil {
			log.Printf("[status] write failed, status stream stops: %v", err)
			return
		}
		<-t.C
	}
}

// openStatusFD opens the inherited status fd.
func openStatusFD(fd int) *os.File {
	return os.NewFile(uintptr(fd), "status")
}
