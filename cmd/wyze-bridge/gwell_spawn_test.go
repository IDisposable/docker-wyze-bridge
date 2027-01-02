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

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
)

func TestGo2RTCRTSPTarget(t *testing.T) {
	tests := []struct {
		name     string
		cfg      config.Config
		wantHost string
		wantPort int
		wantErr  bool
	}{
		{"embedded default port", config.Config{}, "127.0.0.1", 8554, false},
		{"embedded custom port", config.Config{Go2RTCRTSPPort: 8555}, "127.0.0.1", 8555, false},
		{"external", config.Config{Go2RTCURL: "http://nvr.lan:1984/", Go2RTCRTSPPort: 8554}, "nvr.lan", 8554, false},
		{"external ipv6", config.Config{Go2RTCURL: "http://[fd00::5]:1984"}, "fd00::5", 8554, false},
		{"external without host", config.Config{Go2RTCURL: "nvr:1984"}, "", 0, true},
	}
	for i := range tests {
		tt := &tests[i]
		host, port, err := go2rtcRTSPTarget(&tt.cfg)
		if (err != nil) != tt.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", tt.name, err, tt.wantErr)
			continue
		}
		if host != tt.wantHost || port != tt.wantPort {
			t.Errorf("%s: got %s:%d, want %s:%d", tt.name, host, port, tt.wantHost, tt.wantPort)
		}
	}
}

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
	err := runGwellProxyOnce(context.Background(), bin, nil, nil, &health, gwellLink{}, zerolog.Nop())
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
		done <- runGwellProxyOnce(context.Background(), bin, nil, restart, &health, gwellLink{}, zerolog.Nop())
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

func TestGwellProxyArgs(t *testing.T) {
	cfg := &config.Config{BridgePort: 5080, GwellPort: 5090, GwellLinger: time.Minute, GwellDeadmanTimeout: 30 * time.Second, GwellStallTimeout: 5 * time.Second}
	got := strings.Join(gwellProxyArgs(cfg), " ")
	want := "--shim-url http://127.0.0.1:5080/internal/wyze --listen 127.0.0.1:5090 --linger 1m0s --deadman-timeout 30s --stall-timeout 5s"
	if got != want {
		t.Errorf("args = %q\nwant   %q", got, want)
	}
	if got := strings.Join(gwellProxyArgs(&config.Config{BridgePort: 5080}), " "); !strings.Contains(got, "--listen 127.0.0.1:5081") {
		t.Errorf("default port: %q", got)
	}
}
