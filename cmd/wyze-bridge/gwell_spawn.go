package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/shimkey"
	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// gwellLink is what the bridge shares with each gwell-proxy run.
type gwellLink struct {
	shimKey string          // opens the bridge's shim, see shimkey
	failed  gwellFailedFunc // gets why a session gave no video; can be nil
}

// spawnGwellProxy runs the gwell-proxy subprocess for the lifetime of
// ctx, restarting it on unexpected exit. The proxy serves each Gwell
// P2P camera as MPEG-TS on loopback, and go2rtc pulls it from there; it
// reads the cameras from our /internal/wyze shim. If ctx is cancelled
// (shutdown), the subprocess dies with us.
//
// If cfg.GwellBinary is set, use it; otherwise look in PATH for
// "gwell-proxy". If nothing is found, log once and return: there is no
// value in restarts when the binary is not shipped (e.g. local dev
// before a container rebuild).
//
// A receive on restart kills the running proxy and starts a new one
// after gwellRestartMin.
func spawnGwellProxy(ctx context.Context, cfg *config.Config, restart <-chan struct{}, health *proc.Tracker, link gwellLink, log zerolog.Logger) {
	bin := cfg.GwellBinary
	if bin == "" {
		if resolved, err := exec.LookPath("gwell-proxy"); err == nil {
			bin = resolved
		} else {
			// The Docker image installs at a fixed path; try it before
			// giving up so runs without the PATH entry still work.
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
	if cfg.Go2RTCURL != "" {
		log.Warn().
			Int("port", cfg.GwellProxyPort()).
			Msg("GO2RTC_URL is set; gwell-proxy listens on loopback, so the external go2rtc must share this network namespace to pull OG cameras")
	}

	args := gwellProxyArgs(cfg)
	var backoff time.Duration
	for ctx.Err() == nil {
		started := time.Now()
		err := runGwellProxyOnce(ctx, bin, args, restart, health, link, log)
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

// gwellProxyArgs is gwell-proxy's command line, without --status-fd.
func gwellProxyArgs(cfg *config.Config) []string {
	args := []string{
		"--shim-url", fmt.Sprintf("http://127.0.0.1:%d/internal/wyze", cfg.BridgePort),
		"--listen", net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.GwellProxyPort())),
		"--linger", cfg.GwellLinger.String(),
	}
	if cfg.GwellDumpDir != "" {
		args = append(args, "--dump-h264", cfg.GwellDumpDir)
	}
	if cfg.GwellDeadmanTimeout > 0 {
		args = append(args, "--deadman-timeout", cfg.GwellDeadmanTimeout.String())
	}
	if cfg.GwellStallTimeout > 0 {
		args = append(args, "--stall-timeout", cfg.GwellStallTimeout.String())
	}
	if cfg.GwellReconnectDelay > 0 {
		args = append(args, "--reconnect-delay", cfg.GwellReconnectDelay.String())
	}
	return args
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
func runGwellProxyOnce(ctx context.Context, bin string, baseArgs []string, restart <-chan struct{}, health *proc.Tracker, link gwellLink, log zerolog.Logger) error {
	args := slices.Clone(baseArgs)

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
	cmd.Env = append(os.Environ(), shimkey.Env+"="+link.shimKey)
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
		Strs("args", args).
		Msg("gwell-proxy started")
	health.Up()

	out := &gwellOutput{log: log}
	relayed := make(chan struct{}, 2)
	// A relay that stops reading blocks gwell-proxy on its next write,
	// so a panic starts reading again.
	relay := func(r *os.File) {
		defer r.Close()
		for safe.Call("gwell-proxy log relay", func() { out.relay(r) }) {
		}
		relayed <- struct{}{}
	}
	safe.Go("gwell-proxy stdout relay", func() { relay(stdout) })
	safe.Go("gwell-proxy stderr relay", func() { relay(stderr) })

	exited := make(chan struct{})
	killed := make(chan string, 1)
	if status != nil {
		watch := newGwellWatch(time.Now(), health, link.failed)
		safe.Go("gwell-proxy status", func() {
			defer status.Close()
			for safe.Call("gwell-proxy status read", func() { watch.read(status, log) }) {
			}
		})
		safe.Go("gwell-proxy watch", func() { watchGwell(cmd, watch, gwellWatchEvery, exited, killed, health, log) })
	}
	safe.Go("gwell-proxy restart", func() {
		select {
		case <-exited:
		case <-restart:
			select {
			case killed <- gwellRestartRequested:
			default:
			}
			_ = proc.Stop(cmd)
		}
	})
	// A panic below must not leave the child running.
	defer safe.OnPanic(func() { _ = proc.Kill(cmd) })

	err = cmd.Wait()
	close(exited)
	// Let the relays finish the crash dump, but don't hang on a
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
