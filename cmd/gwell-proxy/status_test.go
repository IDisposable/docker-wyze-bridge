package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func resetStats() {
	statsMu.Lock()
	stats = map[string]*camStats{}
	statsMu.Unlock()
}

func TestNoteSession(t *testing.T) {
	failed := errors.New("stalled")
	for _, tc := range []struct {
		name  string
		err   error
		cut   bool
		bytes uint64
		want  bool
	}{
		{"cut wait and no video", failed, true, 0, true},
		{"cut wait and video", failed, true, 1, false},
		{"failed before the probe", failed, false, 0, false},
		{"the viewer left", nil, true, 0, false},
	} {
		var s camStats
		s.noteSession(tc.err, tc.cut, tc.bytes)
		if got := s.fullDetectWait.Load(); got != tc.want {
			t.Errorf("%s: full wait = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSnapshotStatus(t *testing.T) {
	resetStats()
	statsFor("garage")
	tr := &writeTracker{inner: &bytes.Buffer{}, stats: statsFor("porch")}
	if _, err := tr.Write([]byte{0, 0, 0, 1, 0x65}); err != nil {
		t.Fatal(err)
	}

	st := snapshotStatus()
	if g := st.Cameras["garage"]; g.Bytes != 0 || !g.LastDataAt.IsZero() {
		t.Errorf("garage = %+v, want no data", g)
	}
	if p := st.Cameras["porch"]; p.Bytes != 5 || p.LastDataAt.IsZero() {
		t.Errorf("porch = %+v, want 5 bytes and a time", p)
	}

	data, _ := json.Marshal(st)
	var back struct {
		Cameras map[string]map[string]any `json:"cameras"`
		Panics  map[string]any            `json:"panics"`
	}
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if _, has := back.Panics["count"]; !has {
		t.Errorf("no panic count: %s", data)
	}
	if _, has := back.Cameras["garage"]["last_data_at"]; has {
		t.Errorf("garage has last_data_at: %s", data)
	}
}

type failWriter struct{ n int }

func (w *failWriter) Write(p []byte) (int, error) {
	w.n++
	return 0, errors.New("closed")
}

func TestRunStatusStopsOnWriteError(t *testing.T) {
	resetStats()
	w := &failWriter{}
	runStatus(w) // returns at once: the first write fails
	if w.n != 1 {
		t.Errorf("writes = %d, want 1", w.n)
	}
}

// Sound alone does not keep a session.
func TestWithoutVideo(t *testing.T) {
	resetStats()
	t.Cleanup(resetStats)
	now := time.Unix(1000, 0)
	h := newHub("QUIET", nil, time.Second)
	h.now = func() time.Time { return now }
	w := newSessionWriter(h.id, newMediaClock(h.now), h.publish)
	started := now
	check := func(what string, want time.Duration) {
		t.Helper()
		if got := h.stats.withoutVideo(started, now); got != want {
			t.Errorf("%s: %s without video, want %s", what, got, want)
		}
	}
	_, _ = w.Write(infoPacket(mediaAudioAAC))
	now = now.Add(10 * time.Second)
	_, _ = w.Write(mediaPacket(0, nil, 1, adtsFrame(100)))
	check("no picture yet", 10*time.Second)

	_, _ = w.Write(mediaPacket(1, annexB(tSPS, tPPS, tIDR), 1, adtsFrame(100)))
	check("picture", 0)

	now = now.Add(31 * time.Second)
	_, _ = w.Write(mediaPacket(0, nil, 2, adtsFrame(100)))
	check("sound alone", 31*time.Second)

	now = now.Add(time.Minute)
	started = now.Add(-5 * time.Second)
	check("next session", 5*time.Second)
}

func TestNoteFailure(t *testing.T) {
	resetStats()
	t.Cleanup(resetStats)
	start := time.Unix(1000, 0)
	s := statsFor("PORCH")
	reason := func() string { return snapshotStatus().Cameras["PORCH"].LastError }

	s.noteFailure(nil, start, start.Add(time.Second))
	if got := reason(); got != "" {
		t.Errorf("no error: reason %q", got)
	}
	s.noteFailure(fmt.Errorf(sessionEnded+"%w", errors.New("no answer")), start, start.Add(time.Minute))
	if c := snapshotStatus().Cameras["PORCH"]; c.LastError != "no answer" || !c.LastErrorAt.Equal(start.Add(time.Minute)) {
		t.Errorf("failed session: %+v", c)
	}

	// Video heals it, and a session that gave video is no failure.
	s.lastVideo.Store(start.Add(2 * time.Minute).UnixNano())
	if got := reason(); got != "" {
		t.Errorf("after video: reason %q", got)
	}
	s.noteFailure(errors.New("stalled"), start.Add(90*time.Second), start.Add(3*time.Minute))
	if got := reason(); got != "" {
		t.Errorf("session with video: reason %q", got)
	}
	s.noteFailure(errors.New(strings.Repeat("é", 500)), start.Add(4*time.Minute), start.Add(5*time.Minute))
	if got := []rune(reason()); len(got) != maxReason+3 {
		t.Errorf("long reason has %d characters", len(got))
	}
}
