package main

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
)

// cam is a camera with its last data and session start; zero is none.
type cam struct{ last, active time.Time }

func statusAt(cams ...cam) gwellStatus {
	st := gwellStatus{Cameras: map[string]gwellCamStatus{}}
	for i, c := range cams {
		st.Cameras[string(rune('a'+i))] = gwellCamStatus{LastDataAt: c.last, ActiveSince: c.active}
	}
	return st
}

func TestGwellVerdict(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Minute)
	stale := now.Add(-gwellAllDeadAfter - time.Second)
	long := now.Add(-time.Hour)
	var none time.Time
	tests := []struct {
		name    string
		started time.Time
		beat    time.Time // zero = no status line yet
		st      gwellStatus
		want    string
	}{
		{"start grace", now.Add(-30 * time.Second), none, gwellStatus{}, ""},
		{"no status", now.Add(-2 * time.Minute), none, gwellStatus{}, "no status"},
		{"status stopped", long, now.Add(-2 * time.Minute), statusAt(cam{fresh, long}), "no status"},
		{"no cameras yet", long, now, statusAt(), ""},
		{"all offline since start", long, now, statusAt(cam{none, long}, cam{none, long}), ""},
		{"one live keeps it", long, now, statusAt(cam{stale, long}, cam{fresh, long}), ""},
		{"one never streamed, other live", long, now, statusAt(cam{none, long}, cam{fresh, long}), ""},
		{"all dead", long, now, statusAt(cam{stale, long}, cam{stale, long}), "no video from any active camera"},
		{"dead and never streamed", long, now, statusAt(cam{stale, long}, cam{none, long}), "no video from any active camera"},
		{"idle cameras do not count", long, now, statusAt(cam{stale, none}, cam{stale, none}), ""},
		{"idle stale, active dead", long, now, statusAt(cam{stale, none}, cam{stale, long}), "no video from any active camera"},
		{"session just started", long, now, statusAt(cam{long, fresh}), ""},
	}
	for _, tt := range tests {
		w := newGwellWatch(tt.started, nil, nil)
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
	w := newGwellWatch(time.Now(), nil, nil)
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
	go watchGwell(cmd, newGwellWatch(time.Now().Add(-2*gwellBeatTimeout), nil, nil), 10*time.Millisecond, exited, killed, &health, zerolog.Nop())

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
	script := "#!/bin/sh\ncase \"$*\" in *'--status-fd 3'*) ;; *) echo 'no --status-fd 3' >&2; exit 8;; esac\n[ \"$GWELL_SHIM_KEY\" = k1 ] || exit 7\ncase \"$*\" in *k1*) exit 6;; esac\necho '{\"cameras\":{}}' >&3 || exit 9\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	var health proc.Tracker
	if err := runGwellProxyOnce(context.Background(), bin, nil, nil, &health, gwellLink{shimKey: "k1"}, zerolog.Nop()); err != nil {
		t.Errorf("err = %v, want the script to find fd 3 (9) and the key (7), not in the flags (6)", err)
	}
}

// Each error goes to the camera once, though every later line repeats it.
func TestGwellWatchReportsFailures(t *testing.T) {
	var got []string
	w := newGwellWatch(time.Now(), nil, func(mac, reason string, at time.Time) {
		got = append(got, mac+" "+reason+" "+at.Format(time.TimeOnly))
	})
	line := func(reason, at string) string {
		return `{"cameras":{"AA":{"last_error":"` + reason + `","last_error_at":"2027-01-01T` + at + `Z"}}}` + "\n"
	}
	w.read(strings.NewReader(
		`{"cameras":{"AA":{"bytes":1}}}`+"\n"+
			line("no answer", "12:00:00")+line("no answer", "12:00:00")+
			line("no answer", "12:01:00")+line("stalled", "12:02:00")), zerolog.Nop())
	want := []string{"AA no answer 12:00:00", "AA no answer 12:01:00", "AA stalled 12:02:00"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
