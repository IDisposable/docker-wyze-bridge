package main

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
)

func statusAt(lastData ...time.Time) gwellStatus {
	var st gwellStatus
	st.Cameras = map[string]struct {
		LastDataAt time.Time `json:"last_data_at"`
	}{}
	for i, at := range lastData {
		c := st.Cameras[string(rune('a'+i))]
		c.LastDataAt = at
		st.Cameras[string(rune('a'+i))] = c
	}
	return st
}

func TestGwellVerdict(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Minute)
	stale := now.Add(-gwellAllDeadAfter - time.Second)
	tests := []struct {
		name    string
		started time.Time
		beat    time.Time // zero = no status line yet
		st      gwellStatus
		want    string
	}{
		{"start grace", now.Add(-30 * time.Second), time.Time{}, gwellStatus{}, ""},
		{"no status", now.Add(-2 * time.Minute), time.Time{}, gwellStatus{}, "no status"},
		{"status stopped", now.Add(-time.Hour), now.Add(-2 * time.Minute), statusAt(fresh), "no status"},
		{"no cameras yet", now.Add(-time.Hour), now, statusAt(), ""},
		{"all offline since start", now.Add(-time.Hour), now, statusAt(time.Time{}, time.Time{}), ""},
		{"one live keeps it", now.Add(-time.Hour), now, statusAt(stale, fresh), ""},
		{"one never streamed, other live", now.Add(-time.Hour), now, statusAt(time.Time{}, fresh), ""},
		{"all dead", now.Add(-time.Hour), now, statusAt(stale, stale), "no video from any camera"},
		{"dead and never streamed", now.Add(-time.Hour), now, statusAt(stale, time.Time{}), "no video from any camera"},
	}
	for _, tt := range tests {
		w := newGwellWatch(tt.started)
		if !tt.beat.IsZero() {
			w.update(tt.st, tt.beat)
		}
		got := w.verdict(now)
		if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: verdict = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestGwellWatchReadsLines(t *testing.T) {
	w := newGwellWatch(time.Now())
	w.read(strings.NewReader("not json\n{\"cameras\":{\"garage\":{\"bytes\":10,\"last_data_at\":\"2026-12-19T12:00:00Z\"}}}\n"), zerolog.Nop())
	if w.beat.IsZero() {
		t.Fatal("no beat after a good line")
	}
	if got := w.last.Cameras["garage"].LastDataAt; !got.Equal(time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("last_data_at = %v", got)
	}
}

func TestWatchGwellKills(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("needs sleep")
	}
	cmd := exec.CommandContext(context.Background(), sleep, "30")
	proc.Configure(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	killed := make(chan string, 1)
	var health proc.Tracker
	health.Up()
	go watchGwell(cmd, newGwellWatch(time.Now().Add(-2*gwellBeatTimeout)), 10*time.Millisecond, exited, killed, &health, zerolog.Nop())

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = proc.Kill(cmd)
		t.Fatal("watchGwell did not kill the process")
	}
	close(exited)
	if reason := <-killed; !strings.Contains(reason, "no status") {
		t.Errorf("reason = %q", reason)
	}
	if s := health.Status(); s.Healthy || !strings.Contains(s.Problem, "no status") {
		t.Errorf("health = %+v", s)
	}
}

func TestRunGwellProxyOncePassesStatusFD(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no status fd on Windows")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("needs /bin/sh")
	}
	bin := t.TempDir() + "/gwell-proxy"
	script := "#!/bin/sh\ncase \"$*\" in *'--status-fd 3'*) ;; *) echo 'no --status-fd 3' >&2; exit 8;; esac\necho '{\"cameras\":{}}' >&3 || exit 9\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	var health proc.Tracker
	if err := runGwellProxyOnce(context.Background(), bin, "http://127.0.0.1:1/internal/wyze", "127.0.0.1", 8554, "", "", 0, nil, nil, &health, zerolog.Nop()); err != nil {
		t.Errorf("err = %v, want the script to find fd 3", err)
	}
}
