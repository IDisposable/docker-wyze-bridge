package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
)

func TestNextGwellBackoff(t *testing.T) {
	tests := []struct {
		name      string
		prev, ran time.Duration
		want      time.Duration
	}{
		{"first", 0, time.Second, gwellRestartMin},
		{"doubles", 4 * time.Second, time.Second, 8 * time.Second},
		{"capped", 50 * time.Second, time.Second, gwellRestartMax},
		{"stable run resets", gwellRestartMax, gwellRestartStable, gwellRestartMin},
	}
	for _, tt := range tests {
		if got := nextGwellBackoff(tt.prev, tt.ran); got != tt.want {
			t.Errorf("%s: nextGwellBackoff(%v, %v) = %v, want %v", tt.name, tt.prev, tt.ran, got, tt.want)
		}
	}
}

func TestGwellOutputCrashAtError(t *testing.T) {
	var buf bytes.Buffer
	o := &gwellOutput{log: zerolog.New(&buf)}
	o.line("2026/12/18 12:00:00 [main] discovery ok")
	o.line("panic: runtime error: index out of range")
	o.line("goroutine 7 [running]:")

	out := buf.String()
	for _, want := range []string{
		`"level":"debug","c":"gwell-proxy","message":"2026/12/18 12:00:00 [main] discovery ok"`,
		`"level":"error","c":"gwell-proxy","message":"panic: runtime error: index out of range"`,
		`"level":"error","c":"gwell-proxy","message":"goroutine 7 [running]:"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %s\n%s", want, out)
		}
	}
	if got := o.lastLine(); got != "goroutine 7 [running]:" {
		t.Errorf("lastLine = %q", got)
	}
}

func TestRunGwellProxyOnceReportsLastLine(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("needs /bin/sh")
	}
	bin := t.TempDir() + "/gwell-proxy"
	script := "#!/bin/sh\necho '2026/12/18 12:00:00 [main] Initial discovery failed: no cameras' >&2\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	var health proc.Tracker
	err := runGwellProxyOnce(context.Background(), bin, "http://127.0.0.1:1/internal/wyze", "127.0.0.1", 8554, "", "", 0, nil, nil, &health, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "Initial discovery failed: no cameras") {
		t.Errorf("err = %v, want the last output line", err)
	}
	if !health.Status().Healthy {
		t.Error("health not up after the proxy started")
	}
}

func TestRunGwellProxyOnceRestart(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("needs /bin/sh")
	}
	bin := t.TempDir() + "/gwell-proxy"
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	restart := make(chan struct{}, 1)
	restart <- struct{}{}
	var health proc.Tracker
	done := make(chan error, 1)
	go func() {
		done <- runGwellProxyOnce(context.Background(), bin, "http://127.0.0.1:1/internal/wyze", "127.0.0.1", 8554, "", "", 0, nil, restart, &health, zerolog.Nop())
	}()
	select {
	case err := <-done:
		killed, ok := errors.AsType[*gwellKilledError](err)
		if !ok || killed.reason != gwellRestartRequested {
			t.Errorf("err = %v, want a kill for %q", err, gwellRestartRequested)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("restart did not kill the proxy")
	}
}
