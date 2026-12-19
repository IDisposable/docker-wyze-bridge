package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
)

// spawnGwellProxy runs the gwell-proxy subprocess for the lifetime of
// ctx, restarting it on unexpected exit. The proxy discovers Gwell
// cameras via our /internal/wyze shim and RTSP-PUSHes their H.264 to
// go2rtc. If ctx is cancelled (shutdown), the subprocess dies with us.
//
// No-op design: if cfg.GwellBinary is set, use it; otherwise look in
// PATH for "gwell-proxy". If nothing found, log once and return —
// there's no value in spamming reconnect attempts when the binary is
// simply not shipped (e.g. during local dev before a container rebuild).
//
// A receive on restart kills the running proxy and starts a new one
// after gwellRestartMin.
func spawnGwellProxy(ctx context.Context, cfg *config.Config, restart <-chan struct{}, health *proc.Tracker, log zerolog.Logger) {
	bin := cfg.GwellBinary
	if bin == "" {
		if resolved, err := exec.LookPath("gwell-proxy"); err == nil {
			bin = resolved
		} else {
			// Fallback: the Docker image installs at a fixed path; try it
			// before giving up so users running without the PATH entry
			// (e.g. minimal systemd envs) still work.
			for _, candidate := range []string{"/usr/local/bin/gwell-proxy", "./gwell-proxy", "./gwell-proxy.exe"} {
				if _, err := os.Stat(candidate); err == nil {
					bin = candidate
					break
				}
			}
		}
	}
	if bin == "" {
		log.Warn().Msg("gwell-proxy binary not found; GW_ cameras will not stream. Set GWELL_BINARY or put gwell-proxy on PATH.")
		return
	}

	shimURL := fmt.Sprintf("http://127.0.0.1:%d/internal/wyze", cfg.BridgePort)
	rtspHost, rtspPort, err := gwellRTSPTarget(cfg)
	if err != nil {
		log.Error().Err(err).Str("url", cfg.Go2RTCURL).Msg("gwell-proxy not started; GW_ cameras will not stream")
		return
	}
	if cfg.Go2RTCURL != "" {
		log.Info().
			Str("rtsp", net.JoinHostPort(rtspHost, strconv.Itoa(rtspPort))).
			Msg("GO2RTC_URL is set; gwell-proxy publishes to the external go2rtc (its RTSP listener must accept unauthenticated publish on GO2RTC_RTSP_PORT)")
	}

	// Diagnostic knobs (GWELL_DUMP_DIR + GWELL_FFMPEG_LOGLEVEL). Both
	// live on Config so the values are visible in a single place rather
	// than scattered env lookups. Defaults: no dump, ffmpeg at warning
	// — debug produces thousands of lines/sec that drown out everything
	// else in the bridge log.
	dumpDir := cfg.GwellDumpDir
	ffmpegLogLevel := cfg.GwellFFmpegLogLevel
	deadmanTimeout := cfg.GwellDeadmanTimeout
	var extraArgs []string
	if cfg.GwellStallTimeout > 0 {
		extraArgs = append(extraArgs, "--stall-timeout", cfg.GwellStallTimeout.String())
	}
	if cfg.GwellReconnectDelay > 0 {
		extraArgs = append(extraArgs, "--reconnect-delay", cfg.GwellReconnectDelay.String())
	}
	if cfg.GwellKeepPublisher {
		extraArgs = append(extraArgs, "--keep-publisher")
	}

	var backoff time.Duration
	for ctx.Err() == nil {
		started := time.Now()
		err := runGwellProxyOnce(ctx, bin, shimURL, rtspHost, rtspPort, dumpDir, ffmpegLogLevel, deadmanTimeout, extraArgs, restart, health, log)
		if ctx.Err() != nil {
			return
		}
		backoff = nextGwellBackoff(backoff, time.Since(started))
		if killed, ok := errors.AsType[*gwellKilledError](err); ok && killed.reason == gwellRestartRequested {
			backoff = gwellRestartMin
			log.Info().Dur("backoff", backoff).Msg("gwell-proxy restart requested")
			health.Restarting(killed.reason)
		} else if ok {
			log.Warn().Dur("backoff", backoff).Msg("gwell-proxy killed; restarting")
			health.Restarting(killed.reason)
		} else if err != nil {
			log.Error().Err(err).Dur("backoff", backoff).Msg("gwell-proxy exited unexpectedly; restarting")
			health.Restarting("exited: " + err.Error())
		} else {
			log.Warn().Dur("backoff", backoff).Msg("gwell-proxy exited on its own; restarting")
			health.Restarting("exited on its own")
		}
		select {
		case <-ctx.Done():
			return
		case <-restart:
		case <-time.After(backoff):
		}
	}
}

// gwellRTSPTarget is the RTSP server gwell-proxy publishes to: the go2rtc
// the bridge registered the camera's publish slot on. That's loopback for
// the embedded go2rtc, or the GO2RTC_URL host for an external one, at
// GO2RTC_RTSP_PORT either way.
func gwellRTSPTarget(cfg *config.Config) (string, int, error) {
	port := cfg.Go2RTCRTSPPort
	if port == 0 {
		port = 8554
	}
	if cfg.Go2RTCURL == "" {
		return "127.0.0.1", port, nil
	}
	u, err := url.Parse(strings.TrimSpace(cfg.Go2RTCURL))
	if err != nil {
		return "", 0, fmt.Errorf("parse GO2RTC_URL: %w", err)
	}
	if u.Hostname() == "" {
		return "", 0, fmt.Errorf("GO2RTC_URL %q has no host", cfg.Go2RTCURL)
	}
	return u.Hostname(), port, nil
}

// gwellRestartRequested is the kill reason for a restart from MQTT.
const gwellRestartRequested = "restart requested"

// gwell-proxy restart backoff: gwellRestartMin after a run that lasted
// gwellRestartStable, otherwise double the last, up to gwellRestartMax.
const (
	gwellRestartMin    = 2 * time.Second
	gwellRestartMax    = time.Minute
	gwellRestartStable = 5 * time.Minute
)

func nextGwellBackoff(prev, ran time.Duration) time.Duration {
	if prev == 0 || ran >= gwellRestartStable {
		return gwellRestartMin
	}
	return min(prev*2, gwellRestartMax)
}

// runGwellProxyOnce starts gwell-proxy and blocks until it exits or
// the parent context cancels. Its output goes to the bridge log at
// debug, except a crash dump, which goes at error. A non-nil error
// carries the last line the proxy printed.
func runGwellProxyOnce(ctx context.Context, bin, shimURL, rtspHost string, rtspPort int, dumpDir, ffmpegLogLevel string, deadmanTimeout time.Duration, extraArgs []string, restart <-chan struct{}, health *proc.Tracker, log zerolog.Logger) error {
	args := []string{
		"--shim-url", shimURL,
		"--rtsp-host", rtspHost,
		"--rtsp-port", strconv.Itoa(rtspPort),
	}
	if dumpDir != "" {
		args = append(args, "--dump-h264", dumpDir)
	}
	if ffmpegLogLevel != "" {
		args = append(args, "--ffmpeg-loglevel", ffmpegLogLevel)
	}
	if deadmanTimeout > 0 {
		args = append(args, "--deadman-timeout", deadmanTimeout.String())
	}
	args = append(args, extraArgs...)

	// Our own pipes rather than StdoutPipe/StderrPipe: Wait closes
	// those as soon as the process exits, which can cut off the end of
	// a crash dump. These read to EOF.
	stdout, stdoutW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, stderrW, err := os.Pipe()
	if err != nil {
		closeFiles(stdout, stdoutW)
		return fmt.Errorf("stderr pipe: %w", err)
	}
	// The status pipe is the child's fd 3. Windows has no ExtraFiles.
	var status, statusW *os.File
	if runtime.GOOS != "windows" {
		status, statusW, err = os.Pipe()
		if err != nil {
			closeFiles(stdout, stdoutW, stderr, stderrW)
			return fmt.Errorf("status pipe: %w", err)
		}
		args = append(args, "--status-fd", strconv.Itoa(gwellStatusFD))
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	proc.Configure(cmd)
	cmd.Stdout, cmd.Stderr = stdoutW, stderrW
	if statusW != nil {
		cmd.ExtraFiles = []*os.File{statusW}
	}
	err = cmd.Start()
	// The child has its own copies now; ours must go or EOF never comes.
	closeFiles(stdoutW, stderrW, statusW)
	if err != nil {
		closeFiles(stdout, stderr, status)
		return fmt.Errorf("start: %w", err)
	}
	log.Info().
		Int("pid", cmd.Process.Pid).
		Str("bin", bin).
		Str("shim", shimURL).
		Str("rtsp", net.JoinHostPort(rtspHost, strconv.Itoa(rtspPort))).
		Msg("gwell-proxy started")
	health.Up()

	out := &gwellOutput{log: log}
	relayed := make(chan struct{}, 2)
	relay := func(r *os.File) {
		defer r.Close()
		out.relay(r)
		relayed <- struct{}{}
	}
	go relay(stdout)
	go relay(stderr)

	exited := make(chan struct{})
	killed := make(chan string, 1)
	if status != nil {
		watch := newGwellWatch(time.Now())
		go func() {
			defer status.Close()
			watch.read(status, log)
		}()
		go watchGwell(cmd, watch, gwellWatchEvery, exited, killed, health, log)
	}
	go func() {
		select {
		case <-exited:
		case <-restart:
			select {
			case killed <- gwellRestartRequested:
			default:
			}
			_ = proc.Kill(cmd)
		}
	}()

	err = cmd.Wait()
	close(exited)
	// Let the relays finish the crash dump, but don't hang on an ffmpeg
	// child that still holds a pipe.
	drain := time.After(2 * time.Second)
	for range 2 {
		select {
		case <-relayed:
		case <-drain:
		}
	}
	select {
	case reason := <-killed:
		return &gwellKilledError{reason: reason}
	default:
	}
	if err != nil {
		if last := out.lastLine(); last != "" {
			return fmt.Errorf("%w (last output: %s)", err, last)
		}
	}
	return err
}

// closeFiles closes each non-nil file.
func closeFiles(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			f.Close()
		}
	}
}

// gwellCrashLineBudget is how much of a crash dump goes at error: the
// panic message and the first goroutine's stack.
const gwellCrashLineBudget = 60

// gwellOutput relays gwell-proxy's output to the bridge log. The proxy
// uses the stdlib log package, so its lines go at debug. A "panic:" or
// "fatal error:" line and the next lines of the dump have no level and
// go at error, so the reason the proxy died is in the log.
type gwellOutput struct {
	log   zerolog.Logger
	mu    sync.Mutex
	crash int
	last  string
}

func (o *gwellOutput) relay(r io.Reader) {
	scanner := bufio.NewScanner(r)
	// Buffer headroom for the occasional long H.264 NAL / diagnostic dump.
	scanner.Buffer(make([]byte, 0, 4096), 1<<20)
	for scanner.Scan() {
		o.line(scanner.Text())
	}
}

func (o *gwellOutput) line(raw string) {
	line := strings.TrimSpace(raw)
	if line == "" {
		return
	}
	o.mu.Lock()
	if strings.HasPrefix(line, "panic:") || strings.HasPrefix(line, "fatal error:") {
		o.crash = gwellCrashLineBudget
	}
	crash := o.crash > 0
	if crash {
		o.crash--
	}
	o.last = line
	o.mu.Unlock()

	if crash {
		o.log.Error().Str("c", "gwell-proxy").Msg(line)
	} else {
		o.log.Debug().Str("c", "gwell-proxy").Msg(line)
	}
}

func (o *gwellOutput) lastLine() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.last
}
