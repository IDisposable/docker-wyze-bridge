// Package go2rtcmgr manages the go2rtc sidecar subprocess.
package go2rtcmgr

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/proc"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// Manager manages the go2rtc subprocess lifecycle.
type Manager struct {
	log          zerolog.Logger
	binaryPath   string
	configPath   string
	apiURL       string
	apiPort      int
	authUsername string
	authPassword string
	cmd          *exec.Cmd
	ready        chan struct{}
	mu           sync.Mutex
	cancel       context.CancelFunc
	exited       chan struct{} // closes when the current process is gone
	// onWarning sees every WRN/ERR line go2rtc prints, after the
	// timestamp/level prefix is stripped. A failed dial is here at once;
	// the health check finds it in the API up to 30s later. See
	// ParseStreamError.
	onWarning func(level, msg string)

	// Supervision. go2rtc is the whole streaming plane, so when it dies
	// on its own (a Go panic exits with status 2) it is started again
	// after restartDelay, which doubles from restartMin up to
	// restartMax while it keeps dying and resets once a run lasts
	// restartStable. onRestart runs after each restarted go2rtc answers
	// its API; the streams the bridge added at runtime are gone by
	// then and have to be added again.
	onRestart     func()
	startedAt     time.Time
	restartDelay  time.Duration
	restartMin    time.Duration
	restartMax    time.Duration
	restartStable time.Duration
	readyTimeout  time.Duration

	// A go2rtc whose process runs but whose API fails apiFailLimit
	// checks in a row, apiCheckEvery apart, is killed; the exit watcher
	// then restarts it like a crash.
	apiCheckEvery time.Duration
	apiFailLimit  int

	// health is go2rtc's status for the bridge's MQTT entities.
	// killReason, set before the supervisor kills go2rtc, is the
	// restart reason the exit watcher records.
	health     proc.Tracker
	killReason string

	// crashLines counts down the lines after a "panic:" or "fatal
	// error:" that are logged at error level. Those lines carry no
	// level prefix, so they'd otherwise go to trace and the reason
	// go2rtc died would never reach the log.
	crashLines atomic.Int32
}

// crashLineBudget is how much of a crash dump reaches the log: the
// panic message and the first goroutine's stack, not every goroutine.
const crashLineBudget = 60

// OnRestart registers a callback for go2rtc having been restarted after
// an unexpected exit, once it is ready again. Runs on its own goroutine.
func (m *Manager) OnRestart(fn func()) {
	m.mu.Lock()
	m.onRestart = fn
	m.mu.Unlock()
}

// OnWarning registers the observer for go2rtc's WRN/ERR lines. Called
// from the relay goroutines; keep it quick and non-blocking.
func (m *Manager) OnWarning(fn func(level, msg string)) {
	m.mu.Lock()
	m.onWarning = fn
	m.mu.Unlock()
}

func (m *Manager) warningObserver() func(level, msg string) {
	m.mu.Lock()
	fn := m.onWarning
	m.mu.Unlock()
	if fn == nil {
		return nil
	}
	return func(level, msg string) {
		safe.Call("go2rtc warning observer", func() { fn(level, msg) })
	}
}

// SetBasicAuth attaches Basic auth credentials so IsHealthy can
// authenticate against a go2rtc that's been password-protected via
// GO2RTC_API_USERNAME / GO2RTC_API_PASSWORD.
func (m *Manager) SetBasicAuth(username, password string) {
	m.authUsername = username
	m.authPassword = password
}

// NewManager creates a new go2rtc process manager. apiPort must
// match the API listen port in the emitted go2rtc.yaml — the
// pre-flight port check and health-check URL both use it.
func NewManager(binaryPath, configPath string, apiPort int, log zerolog.Logger) *Manager {
	if apiPort <= 0 {
		apiPort = 1984
	}
	return &Manager{
		log:        log,
		binaryPath: binaryPath,
		configPath: configPath,
		apiPort:    apiPort,
		apiURL:     fmt.Sprintf("http://127.0.0.1:%d", apiPort),
		ready:      make(chan struct{}),

		restartMin:    2 * time.Second,
		restartMax:    time.Minute,
		restartStable: 5 * time.Minute,
		readyTimeout:  15 * time.Second,
		apiCheckEvery: 30 * time.Second,
		apiFailLimit:  3,
	}
}

// APIURL returns the base URL for the go2rtc API.
func (m *Manager) APIURL() string {
	return m.apiURL
}

// Start launches the go2rtc subprocess.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.cmd != nil {
		return fmt.Errorf("go2rtc already running")
	}

	// Pre-flight: if something is already listening on the API port
	// it's almost certainly an orphaned go2rtc from a previous run.
	// Fail fast with a clear error instead of silently talking to the
	// stale instance.
	portAddr := fmt.Sprintf(":%d", m.apiPort)
	if err := checkPortFree(portAddr); err != nil {
		return fmt.Errorf("go2rtc port pre-flight: %w "+
			"(hint: 'pkill go2rtc' to clear an orphan)", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	if err := m.spawnLocked(ctx); err != nil {
		cancel()
		return err
	}
	go safe.Loop(ctx, "go2rtc api watch", m.watchAPI)
	return nil
}

// watchAPI kills go2rtc when its process runs but its API stops
// answering. It checks only a go2rtc that answered once (ready closed),
// so a start or restart in progress is left to WaitReady.
func (m *Manager) watchAPI(ctx context.Context) {
	t := time.NewTicker(m.apiCheckEvery)
	defer t.Stop()
	fails := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.mu.Lock()
		cmd, ready := m.cmd, m.ready
		m.mu.Unlock()
		if cmd == nil || !isClosed(ready) {
			fails = 0
			continue
		}
		if m.IsHealthy(ctx) {
			if fails > 0 {
				m.health.Up()
			}
			fails = 0
			continue
		}
		if ctx.Err() != nil {
			return
		}
		fails++
		m.health.Down(apiDeadReason)
		if fails < m.apiFailLimit {
			m.log.Warn().Int("failed_checks", fails).Msg("go2rtc API not answering")
			continue
		}
		m.log.Error().Int("failed_checks", fails).Msg("go2rtc API not answering; killing go2rtc")
		m.kill(cmd, apiDeadReason)
		fails = 0
	}
}

const (
	apiDeadReason   = "API not answering"
	requestedReason = "restart requested"
)

// Restart stops go2rtc. The exit watcher starts it again after
// restartMin, and OnRestart adds the streams back.
func (m *Manager) Restart() error {
	m.mu.Lock()
	cmd := m.cmd
	if cmd == nil {
		m.mu.Unlock()
		return errors.New("go2rtc is not running")
	}
	m.restartDelay = 0
	m.mu.Unlock()
	m.log.Info().Msg("go2rtc restart requested")
	m.kill(cmd, requestedReason)
	return nil
}

// kill stops cmd (see proc.Stop) and records why, for the exit watcher.
func (m *Manager) kill(cmd *exec.Cmd, reason string) {
	m.mu.Lock()
	m.killReason = reason
	m.mu.Unlock()
	_ = proc.Stop(cmd)
}

// Health returns go2rtc's status tracker.
func (m *Manager) Health() *proc.Tracker {
	return &m.health
}

func isClosed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// spawnLocked starts one go2rtc process under ctx and watches it. The
// caller holds m.mu.
func (m *Manager) spawnLocked(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, m.binaryPath, "-config", m.configPath)
	proc.Configure(cmd)

	// Our own pipes rather than StdoutPipe/StderrPipe: Wait closes
	// those as soon as the process exits, which can cut off the end of
	// a crash dump still sitting in the pipe. These read to EOF.
	stdout, stdoutW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, stderrW, err := os.Pipe()
	if err != nil {
		stdout.Close()
		stdoutW.Close()
		return fmt.Errorf("stderr pipe: %w", err)
	}
	cmd.Stdout, cmd.Stderr = stdoutW, stderrW

	err = cmd.Start()
	// The child has its own copies now; ours must go or EOF never comes.
	stdoutW.Close()
	stderrW.Close()
	if err != nil {
		stdout.Close()
		stderr.Close()
		return fmt.Errorf("start go2rtc: %w", err)
	}
	exited := make(chan struct{})
	m.cmd, m.exited = cmd, exited
	m.startedAt = time.Now()
	m.crashLines.Store(0)

	m.log.Info().
		Str("binary", m.binaryPath).
		Str("config", m.configPath).
		Int("pid", m.cmd.Process.Pid).
		Msg("go2rtc started")

	// Relay stdout/stderr through zerolog.
	relayed := make(chan struct{}, 2)
	// A relay that stops reading blocks go2rtc on its next write, so a
	// panic starts a new scanner on the same pipe.
	relay := func(r *os.File) {
		defer r.Close()
		for safe.Call("go2rtc log relay", func() { m.relayOutput(bufio.NewScanner(r)) }) {
		}
		relayed <- struct{}{}
	}
	safe.Go("go2rtc stdout relay", func() { relay(stdout) })
	safe.Go("go2rtc stderr relay", func() { relay(stderr) })

	// Monitor process exit
	safe.Go("go2rtc exit watch", func() {
		// After a panic go2rtc must still come back.
		err := cmd.Wait()
		close(exited)
		// Let the relays finish the crash dump before saying it died,
		// but don't hang on a grandchild (ffmpeg) holding a pipe open.
		drain := time.After(2 * time.Second)
	relays:
		for range 2 {
			select {
			case <-relayed:
			case <-drain:
				break relays
			}
		}
		m.mu.Lock()
		if m.cmd == cmd {
			m.cmd = nil
		}
		reason := m.killReason
		m.killReason = ""
		m.mu.Unlock()
		if reason != "" && ctx.Err() == nil {
			m.health.Restarting(reason)
			safe.Go("go2rtc restart", func() { m.restartAfterCrash(ctx) })
		} else if err != nil && ctx.Err() == nil {
			m.log.Error().Err(err).Msg("go2rtc exited unexpectedly")
			m.health.Restarting("exited: " + err.Error())
			safe.Go("go2rtc restart", func() { m.restartAfterCrash(ctx) })
		} else if ctx.Err() == nil {
			// Exit status 0 without being asked to stop is still go2rtc
			// gone; bring it back the same way.
			m.log.Warn().Msg("go2rtc exited on its own")
			m.health.Restarting("exited on its own")
			safe.Go("go2rtc restart", func() { m.restartAfterCrash(ctx) })
		} else {
			m.log.Info().Msg("go2rtc stopped")
		}
	}, func() {
		m.mu.Lock()
		if m.cmd == cmd {
			m.cmd = nil
		}
		m.mu.Unlock()
		if ctx.Err() == nil {
			safe.Go("go2rtc restart", func() { m.restartAfterCrash(ctx) })
		}
	})

	return nil
}

// nextRestartDelay picks the wait before the next restart: restartMin
// after a run that lasted restartStable, otherwise double the last.
func (m *Manager) nextRestartDelay(now time.Time) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.restartDelay == 0 || now.Sub(m.startedAt) >= m.restartStable {
		m.restartDelay = m.restartMin
	} else {
		m.restartDelay = min(m.restartDelay*2, m.restartMax)
	}
	return m.restartDelay
}

// restartAfterCrash brings go2rtc back after it died on its own: wait,
// start it, wait for its API, then tell the bridge so it can add its
// streams again. A start that fails, or a process that never answers,
// goes round again with a longer wait. Stop (ctx cancelled) ends it.
func (m *Manager) restartAfterCrash(ctx context.Context) {
	delay := m.nextRestartDelay(time.Now())
	m.log.Warn().Dur("in", delay).Msg("restarting go2rtc")
	select {
	case <-ctx.Done():
		return
	case <-time.After(delay):
	}

	m.mu.Lock()
	if ctx.Err() != nil || m.cmd != nil {
		m.mu.Unlock()
		return
	}
	m.ready = make(chan struct{})
	err := m.spawnLocked(ctx)
	cmd := m.cmd
	m.mu.Unlock()
	if err != nil {
		m.log.Error().Err(err).Msg("go2rtc restart failed")
		safe.Go("go2rtc restart", func() { m.restartAfterCrash(ctx) })
		return
	}

	if err := m.WaitReady(ctx, m.readyTimeout); err != nil {
		if ctx.Err() != nil {
			return
		}
		// Kill it; the exit watcher schedules the next attempt.
		m.log.Error().Err(err).Msg("restarted go2rtc never answered; killing it")
		m.kill(cmd, "no answer after restart")
		return
	}

	m.mu.Lock()
	fn := m.onRestart
	m.mu.Unlock()
	if fn != nil {
		safe.Call("go2rtc on restart", fn)
	}
}

// Stop stops go2rtc and waits for its end, so that it can close the
// camera sessions. A bridge that ends first takes the container down.
func (m *Manager) Stop() error {
	m.mu.Lock()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	// Reset ready channel for potential restart
	m.ready = make(chan struct{})
	exited := m.exited
	m.mu.Unlock()

	if exited == nil {
		return nil
	}
	select {
	case <-exited:
		return nil
	case <-time.After(proc.StopGrace + time.Second):
		return errors.New("go2rtc did not end")
	}
}

// WaitReady polls the go2rtc API until it responds or the timeout expires.
func (m *Manager) WaitReady(ctx context.Context, timeout time.Duration) error {
	m.mu.Lock()
	ready := m.ready
	m.mu.Unlock()
	deadline := time.After(timeout)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return fmt.Errorf("go2rtc not ready after %v", timeout)
		case <-ticker.C:
			if m.IsHealthy(ctx) {
				select {
				case <-ready:
				default:
					close(ready)
				}
				m.log.Info().Msg("go2rtc is ready")
				m.health.Up()
				return nil
			}
		}
	}
}

// IsHealthy checks if go2rtc is responding to API requests.
func (m *Manager) IsHealthy(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, "GET", m.apiURL+"/api/streams", nil)
	if err != nil {
		return false
	}
	if m.authUsername != "" && m.authPassword != "" {
		req.SetBasicAuth(m.authUsername, m.authPassword)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// checkPortFree verifies that nothing is already listening on the given
// address (e.g. ":1984"). Returns an error if the port is occupied.
func checkPortFree(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("port %s in use: %w", addr, err)
	}
	ln.Close()
	return nil
}

// relayOutput reads scanner lines and re-emits them through zerolog.
func (m *Manager) relayOutput(scanner *bufio.Scanner) {
	for scanner.Scan() {
		line := scanner.Text()
		m.emitLogLine(line)
	}
}

// emitLogLine parses go2rtc log lines and re-emits at appropriate levels.
//
// go2rtc uses zerolog's console writer, so its output is:
//
//	"HH:MM:SS.mmm LVL [module] message"
//
// where LVL is one of TRC DBG INF WRN ERR FTL PNC. Note the zerolog
// *abbreviation* — not "[DEBUG]" style.
//
// Some stdout lines lack the prefix entirely — most visibly the "[OOO]"
// out-of-order packet reports from go2rtc's Wyze TUTK reassembler, which
// are raw fmt.Print output. We treat any unparseable line as trace-level
// noise so it only shows at LOG_LEVEL=trace.
//
// We also drop the redundant timestamp/level prefix from parsed lines —
// our own zerolog already renders a timestamp and level.
func (m *Manager) emitLogLine(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	if shouldSuppressGo2RTCLogLine(line) {
		return
	}
	line = hideSecrets(line)
	if strings.HasPrefix(line, "panic: ") || strings.HasPrefix(line, "fatal error: ") {
		m.crashLines.Store(crashLineBudget)
	}
	if m.crashLines.Load() > 0 && m.crashLines.Add(-1) >= 0 {
		m.log.Error().Msg(line)
		return
	}

	parts := strings.SplitN(line, " ", 3)
	if len(parts) == 3 {
		switch parts[1] {
		case "TRC", "DBG":
			m.log.Trace().Msg(parts[2])
			return
		case "INF":
			m.log.Debug().Msg(parts[2]) // go2rtc INF → our debug to keep noise down
			return
		case "WRN":
			m.log.Warn().Msg(parts[2])
			if fn := m.warningObserver(); fn != nil {
				fn("warn", parts[2])
			}
			return
		case "ERR", "FTL", "PNC":
			m.log.Error().Msg(parts[2])
			if fn := m.warningObserver(); fn != nil {
				fn("error", parts[2])
			}
			return
		}
	}
	m.log.Trace().Msg(line)
}

var (
	loginRE = regexp.MustCompile(`(rtsp[sx]?://)[^/@\s]+@`)
	enrRE   = regexp.MustCompile(`(\b(?:parent_)?enr=)[^&\s]+`)
)

// hideSecrets removes a camera's RTSP login and TUTK key from line: go2rtc
// logs the source URL of a failed producer.
func hideSecrets(line string) string {
	return enrRE.ReplaceAllString(loginRE.ReplaceAllString(line, "$1***@"), "$1***")
}

// ParseStreamError pulls the stream name and error text out of a go2rtc
// warning that names its stream, such as
//
//	[rtsp] error="streams: wyze: connect failed: discovery timeout" stream=side_garage
//
// Lines without a stream= token (the mjpeg snapshot path, for one)
// can't be attributed and return ok=false.
func ParseStreamError(msg string) (stream, errText string, ok bool) {
	_, after, ok := strings.Cut(msg, "stream=")
	if !ok {
		return "", "", false
	}
	fields := strings.Fields(after)
	if len(fields) == 0 {
		return "", "", false
	}
	stream = strings.Trim(fields[0], `"`)
	if stream == "" {
		return "", "", false
	}
	if _, rest, ok := strings.Cut(msg, `error="`); ok {
		if quoted, _, ok := strings.Cut(rest, `"`); ok {
			errText = quoted
		}
	}
	if errText == "" {
		// No quoted error: use the message minus the stream token so
		// the camera still gets something readable.
		errText = strings.TrimSpace(strings.Replace(msg, "stream="+stream, "", 1))
	}
	// go2rtc prefixes every source error with "streams: "; drop it, the
	// camera card has no room for boilerplate.
	errText = strings.TrimPrefix(errText, "streams: ")
	return stream, errText, true
}

func shouldSuppressGo2RTCLogLine(line string) bool {
	return strings.HasPrefix(line, "[OOO]") && strings.Contains(line, " - reset")
}
