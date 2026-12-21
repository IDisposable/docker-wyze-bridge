package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func resetStats() {
	statsMu.Lock()
	stats = map[string]*camStats{}
	statsMu.Unlock()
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
