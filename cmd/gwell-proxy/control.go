package main

// Night-vision control socket: $STATE_DIR/gwell-control.sock.
//
// One request per connection: one JSON line in, one JSON line out, then
// close.
//
// Nothing here runs on the video path. Each request is handed to the
// camera's controller (camControl, ctlbroker.go), which runs it on a short
// dedicated control session, not the video session: the Gwell server
// answers settings traffic only on the account's newest session. The
// registry mutex is never held across Control.
//
// Logging: one line per request, stream name only. Never device IDs,
// TIDs, session or routing IDs, tokens, or JSON bodies.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
)

const (
	controlSockName   = "gwell-control.sock"
	controlMaxPath    = 104 // macOS sun_path; Linux allows 108
	controlMaxLine    = 4096
	controlIODeadline = 5 * time.Second
	controlLockWait   = 20 * time.Second
	// The caps bound a whole request once it holds the camera's lock.
	// Requests for different cameras run side by side on the shared
	// control session (up to gwell.MaxControlJobs, which is at least
	// controlMaxConns), reads included, so no request waits for another
	// camera's job except to let a retired session drain, and the waits
	// below do not depend on the number of cameras. Worst cases
	// (TestCapsCoverWorstCase):
	//
	//	open: a retired session's running jobs end (one set job: 8 s read +
	//	      6 s write = 14 s; a no-reply retry kept on the session starts
	//	      no later than the retire, so it adds nothing: retry 8 + write
	//	      6), then the 12 s close gap (this also covers the 18 s
	//	      handshake gap and a video handshake's hold on the connect
	//	      lock), then token 5 s + handshake 10 s = 41 s.
	//	get:  open 41 + read 8 + its same-session retry 8 = 57 s <= 60 s.
	//	set:  open 41 + read 16 (with retry) + write 6 + 15 s confirm
	//	      window + the last re-read 4 = 82 s <= 90 s. The 0xAE goes out
	//	      at 57 s, leaving 33 s >= the 21 s write budget.
	//
	// A session superseded under a request that found it open: the read
	// gets no ACK (8 s), the session retires, and the request opens a
	// fresh one as above, counted from the retire (41 s). The read on the
	// fresh session is the request's one retry, so it is the last read:
	//
	//	get:  8 + 41 + read 8 = 57 s <= 60 s.
	//	set:  the 0xAE goes out by 8 + 41 + 8 = 57 s, leaving 33 s >= the
	//	      write budget; 57 + 6 + 15 + 4 = 82 s <= 90 s.
	//
	// Rarer cases (a handshake retry, a session superseded under a request
	// that had to open it first) are budget-gated or cut off by the cap: a
	// get ends internal/timeout, a set is refused before its 0xAE
	// (internal/timeout, accepted "no"), or a set whose write went out is
	// accepted unknown and held. A client's deadline should be lockWait +
	// cap + I/O + margin.
	controlGetCap      = 60 * time.Second
	controlSetCap      = 90 * time.Second
	controlPendingHold = 30 * time.Second
	controlMaxConns    = 16
)

var controlCameraRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// controller is what the registry needs from a live session.
type controller interface {
	Control(ctx context.Context, req gwell.ControlRequest) gwell.ControlResult
	ControlReady() bool
}

// camEntry's pendingUntil/pendingTarget are the write-pending hold:
// after a write that was sent but not confirmed, single-lens sets are
// refused until pendingUntil, or until a read shows pendingTarget (proof
// the write landed). pendingTarget is -1 when the written value is not
// known; then only expiry ends the hold.
type camEntry struct {
	sess          controller // nil = down
	sem           chan struct{}
	pendingUntil  time.Time
	pendingTarget int
}

type registry struct {
	mu   sync.Mutex
	cams map[string]*camEntry
}

func newRegistry() *registry { return &registry{cams: map[string]*camEntry{}} }

// add registers a stream name; an empty name is never registered.
func (r *registry) add(name string) {
	if name == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.cams[name]; !ok {
		r.cams[name] = &camEntry{sem: make(chan struct{}, 1), pendingTarget: -1}
	}
}

// setSession installs sess for name (registering it if needed). A nil
// sess marks the camera down.
func (r *registry) setSession(name string, sess controller) {
	if name == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.cams[name]
	if !ok {
		e = &camEntry{sem: make(chan struct{}, 1), pendingTarget: -1}
		r.cams[name] = e
	}
	e.sess = sess
}

// clearSession marks name down only if sess is still the installed one.
func (r *registry) clearSession(name string, sess controller) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.cams[name]; ok && e.sess == sess {
		e.sess = nil
	}
}

func (r *registry) get(name string) *camEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cams[name]
}

func (r *registry) has(name string) bool { return r.get(name) != nil }

func (r *registry) session(e *camEntry) controller {
	r.mu.Lock()
	defer r.mu.Unlock()
	return e.sess
}

func (r *registry) pending(e *camEntry, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return now.Before(e.pendingUntil)
}

func (r *registry) setPending(e *camEntry, until time.Time, target int) {
	r.mu.Lock()
	e.pendingUntil, e.pendingTarget = until, target
	r.mu.Unlock()
}

func (r *registry) clearPending(e *camEntry) { r.setPending(e, time.Time{}, -1) }

// clearPendingIfSeen ends the hold only when raw is the pending write's
// value. A read in the ~10 s after a write can return the OLD value, so a
// bare ok read proves nothing.
func (r *registry) clearPendingIfSeen(e *camEntry, raw int) {
	r.mu.Lock()
	if e.pendingTarget >= 0 && raw == e.pendingTarget {
		e.pendingUntil, e.pendingTarget = time.Time{}, -1
	}
	r.mu.Unlock()
}

type listCam struct {
	Camera string `json:"camera"`
	Lenses int    `json:"lenses"`
	State  string `json:"state"`
}

// list snapshots the registry; ControlReady is an atomic read, safe to
// call under the mutex.
func (r *registry) list() []listCam {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]listCam, 0, len(r.cams))
	for name, e := range r.cams {
		st := "down"
		if e.sess != nil {
			st = "connecting"
			if e.sess.ControlReady() {
				st = "streaming"
			}
		}
		out = append(out, listCam{Camera: name, Lenses: 2, State: st})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Camera < out[j].Camera })
	return out
}

// ---------------------------------------------------------------------
// Wire structs. Key order is struct field order.
// ---------------------------------------------------------------------

type ctlRequest struct {
	Op     string  `json:"op"`
	Camera string  `json:"camera"`
	Lens   *string `json:"lens"`
	Mode   *string `json:"mode"`
}

type listReply struct {
	OK      bool      `json:"ok"`
	Cameras []listCam `json:"cameras"`
}

type getReply struct {
	OK        bool   `json:"ok"`
	Camera    string `json:"camera"`
	Pan       string `json:"pan"`
	Fixed     string `json:"fixed"`
	Raw       int    `json:"raw"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

type setReply struct {
	OK        bool   `json:"ok"`
	Camera    string `json:"camera"`
	Lens      string `json:"lens"`
	Mode      string `json:"mode"`
	Pan       string `json:"pan"`
	Fixed     string `json:"fixed"`
	Raw       int    `json:"raw"`
	BeforeRaw int    `json:"before_raw"`
	Changed   bool   `json:"changed"`
	Confirmed bool   `json:"confirmed"`
	Accepted  string `json:"accepted"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

type errReply struct {
	OK        bool   `json:"ok"`
	Camera    string `json:"camera"`
	Error     string `json:"error"`
	Detail    string `json:"detail"`
	Code      *int   `json:"code,omitempty"`
	Accepted  string `json:"accepted,omitempty"`
	Pan       string `json:"pan,omitempty"`
	Fixed     string `json:"fixed,omitempty"`
	Raw       *int   `json:"raw,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

var (
	modeByName = map[string]uint8{"auto": 0, "off": 1, "on": 2}
	modeNames  = [3]string{"auto", "off", "on"}
	lensByName = map[string]gwell.ControlLens{"both": gwell.LensBoth, "pan": gwell.LensPan, "fixed": gwell.LensFixed}
)

func lensModes(raw int) (pan, fixed string) {
	p, f := raw&0xff, (raw>>8)&0xff
	if p < len(modeNames) {
		pan = modeNames[p]
	}
	if f < len(modeNames) {
		fixed = modeNames[f]
	}
	return pan, fixed
}

// ---------------------------------------------------------------------
// Server
// ---------------------------------------------------------------------

type controlServer struct {
	reg      *registry
	ln       net.Listener
	path     string
	now      func() time.Time
	logf     func(format string, args ...interface{})
	lockWait time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	conns  chan struct{}
	wg     sync.WaitGroup
	once   sync.Once
}

// startControlServer binds $stateDir/gwell-control.sock. It returns nil
// (after one log line) when control is disabled; video is unaffected.
// Call it before any other goroutine creates files: the umask is
// process-wide.
func startControlServer(reg *registry, stateDir string, logf func(string, ...interface{})) *controlServer {
	if stateDir == "" {
		logf("gwell-control: disabled (STATE_DIR not set)")
		return nil
	}
	path := filepath.Join(stateDir, controlSockName)
	if len(path) >= controlMaxPath {
		logf("gwell-control: disabled (socket path is %d bytes, limit %d)", len(path), controlMaxPath-1)
		return nil
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			logf("gwell-control: %s exists and is not a socket; control disabled", controlSockName)
			return nil
		}
		if err := os.Remove(path); err != nil {
			logf("gwell-control: cannot remove stale %s (%s); control disabled", controlSockName, errnoText(err))
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		logf("gwell-control: cannot stat %s (%s); control disabled", controlSockName, errnoText(err))
		return nil
	}

	old := syscall.Umask(0o177)
	ln, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		logf("gwell-control: listen failed (%s); control disabled", errnoText(err))
		return nil
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		logf("gwell-control: chmod failed (%s); control disabled", errnoText(err))
		return nil
	}
	s := newControlServer(reg, ln, path, time.Now, logf)
	logf("gwell-control: listening on $STATE_DIR/%s", controlSockName)
	s.wg.Add(1)
	go s.serve()
	return s
}

func newControlServer(reg *registry, ln net.Listener, path string, now func() time.Time, logf func(string, ...interface{})) *controlServer {
	ctx, cancel := context.WithCancel(context.Background())
	return &controlServer{
		reg: reg, ln: ln, path: path, now: now, logf: logf, lockWait: controlLockWait,
		ctx: ctx, cancel: cancel, conns: make(chan struct{}, controlMaxConns),
	}
}

// errnoText keeps paths out of logs: only the errno text survives.
func errnoText(err error) string {
	var en syscall.Errno
	if errors.As(err, &en) {
		return en.Error()
	}
	return "error"
}

// stop closes the listener, removes the socket and cancels in-flight
// requests (they reply session-lost/shutdown). Safe on nil and twice.
func (s *controlServer) stop() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		s.ln.Close()
		if fi, err := os.Lstat(s.path); err == nil && fi.Mode()&os.ModeSocket != 0 {
			os.Remove(s.path)
		}
		s.cancel()
		s.wg.Wait()
	})
}

func (s *controlServer) serve() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			if s.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		select {
		case s.conns <- struct{}{}:
		default:
			c.Close() // full: no reply
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-s.conns }()
			defer c.Close()
			s.handleConn(c)
		}()
	}
}

func (s *controlServer) handleConn(c net.Conn) {
	_ = c.SetReadDeadline(s.now().Add(controlIODeadline))
	// On stop, cut an idle read short so shutdown never waits on a
	// client that connected and sent nothing.
	stopWatch := context.AfterFunc(s.ctx, func() { _ = c.SetReadDeadline(time.Unix(1, 0)) })
	line, tooLong := readLine(c)
	stopWatch()
	reply, logLine := s.handle(line, tooLong)
	if logLine != "" {
		s.logf("%s", logLine)
	}
	_ = c.SetWriteDeadline(s.now().Add(controlIODeadline))
	_, _ = c.Write(reply)
}

// readLine reads one request line through a 4097-byte LimitReader.
func readLine(r io.Reader) (line []byte, tooLong bool) {
	br := bufio.NewReaderSize(io.LimitReader(r, controlMaxLine+1), controlMaxLine+1)
	line, _ = br.ReadBytes('\n')
	if len(line) > controlMaxLine || (len(line) == controlMaxLine && line[len(line)-1] != '\n') {
		return nil, true
	}
	return line, false
}

// handle turns one request line into one reply line and at most one log
// line. It never panics: a panic becomes internal/panic.
func (s *controlServer) handle(line []byte, tooLong bool) (reply []byte, logLine string) {
	start := s.now()
	var (
		req     ctlRequest
		isSet   bool
		logCam  = "-"
		logHead = "?"
	)
	elapsed := func() int64 { return s.now().Sub(start).Milliseconds() }
	fail := func(cam, err, detail string) ([]byte, string) {
		r := errReply{Camera: cam, Error: err, Detail: detail, ElapsedMS: elapsed()}
		if isSet {
			r.Accepted = "no"
		}
		return marshalLine(r), fmt.Sprintf("gwell-control: %s %s -> %s/%s", logCam, logHead, err, detail)
	}
	defer func() {
		if p := recover(); p != nil {
			reply, logLine = fail(req.Camera, "internal", "panic")
			if !controlCameraRE.MatchString(req.Camera) {
				reply, logLine = fail("", "internal", "panic")
			}
		}
	}()

	if tooLong {
		return fail("", "bad-request", "line-too-long")
	}
	if d := decodeRequest(line, &req); d != "" {
		return fail("", "bad-request", d)
	}
	switch req.Op {
	case "list":
		return marshalLine(listReply{OK: true, Cameras: s.reg.list()}), ""
	case "get", "set":
	default:
		return fail("", "bad-request", "bad-op")
	}
	isSet = req.Op == "set"
	logHead = req.Op
	if !controlCameraRE.MatchString(req.Camera) {
		return fail("", "bad-request", "bad-camera")
	}
	cam := req.Camera
	if s.reg.has(cam) {
		logCam = cam // only a registered stream name is ever logged
	}

	creq := gwell.ControlRequest{Op: gwell.OpGet, Lens: gwell.LensBoth}
	lensName := "both"
	if req.Lens != nil {
		l, ok := lensByName[*req.Lens]
		if !ok {
			return fail(cam, "bad-request", "bad-lens")
		}
		creq.Lens, lensName = l, *req.Lens
	}
	modeName := ""
	if isSet {
		creq.Op = gwell.OpSet
		if req.Lens == nil {
			return fail(cam, "bad-request", "missing-lens")
		}
		if req.Mode == nil {
			return fail(cam, "bad-request", "bad-mode")
		}
		m, ok := modeByName[*req.Mode]
		if !ok {
			return fail(cam, "bad-request", "bad-mode")
		}
		creq.Mode, modeName = m, *req.Mode
		logHead = fmt.Sprintf("set lens=%s mode=%s", lensName, modeName)
	} else if req.Mode != nil {
		return fail(cam, "bad-request", "bad-mode")
	}

	e := s.reg.get(cam)
	if e == nil {
		return fail(cam, "unknown-camera", "not-served")
	}

	timer := time.NewTimer(s.lockWait)
	select {
	case e.sem <- struct{}{}:
		timer.Stop()
	case <-timer.C:
		return fail(cam, "busy", "lock-wait")
	case <-s.ctx.Done():
		timer.Stop()
		return fail(cam, "session-lost", "shutdown")
	}
	defer func() { <-e.sem }()

	if isSet && creq.Lens != gwell.LensBoth && s.reg.pending(e, s.now()) {
		return fail(cam, "write-pending", "unconfirmed-write")
	}
	sess := s.reg.session(e)
	if sess == nil {
		return fail(cam, "not-streaming", "down")
	}

	limit := controlGetCap
	if isSet {
		limit = controlSetCap
	}
	ctx, cancel := context.WithTimeout(s.ctx, limit)
	res := sess.Control(ctx, creq)
	cancel()
	if res.Err == "internal" && res.Detail == "timeout" && s.ctx.Err() != nil {
		res.Err, res.Detail = "session-lost", "shutdown"
	}

	switch {
	case isSet && (res.Accepted == "yes" || res.Accepted == "unknown") && !res.Confirmed:
		s.reg.setPending(e, s.now().Add(controlPendingHold), res.Target)
	case isSet && res.Err == "" && res.Confirmed:
		// This write landed and supersedes any earlier one.
		s.reg.clearPending(e)
	case !isSet && res.Err == "":
		s.reg.clearPendingIfSeen(e, res.Raw)
	}

	ms := elapsed()
	dur := fmt.Sprintf("%.1fs", float64(ms)/1000)
	if res.Err != "" {
		r := errReply{Camera: cam, Error: res.Err, Detail: res.Detail, ElapsedMS: ms}
		if isSet {
			r.Accepted = res.Accepted
			if r.Accepted == "" {
				r.Accepted = "no"
			}
		}
		if res.Err == "ack-code" || res.Err == "af-error" {
			code := res.Code
			r.Code = &code
		}
		if res.Raw >= 0 {
			raw := res.Raw
			r.Raw = &raw
			r.Pan, r.Fixed = lensModes(raw)
		}
		ll := fmt.Sprintf("gwell-control: %s %s -> %s/%s", logCam, logHead, res.Err, res.Detail)
		if isSet {
			ll += " accepted=" + r.Accepted
		}
		return marshalLine(r), ll + " " + dur
	}
	pan, fixed := lensModes(res.Raw)
	if !isSet {
		return marshalLine(getReply{OK: true, Camera: cam, Pan: pan, Fixed: fixed, Raw: res.Raw, ElapsedMS: ms}),
			fmt.Sprintf("gwell-control: %s get -> ok %s", logCam, dur)
	}
	r := setReply{
		OK: true, Camera: cam, Lens: lensName, Mode: modeName, Pan: pan, Fixed: fixed,
		Raw: res.Raw, BeforeRaw: res.BeforeRaw, Changed: res.Changed, Confirmed: res.Confirmed,
		Accepted: res.Accepted, ElapsedMS: ms,
	}
	return marshalLine(r), fmt.Sprintf("gwell-control: %s %s -> ok confirmed %s", logCam, logHead, dur)
}

// decodeRequest strictly decodes one line; it returns a bad-request
// detail or "".
func decodeRequest(line []byte, req *ctlRequest) string {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(req); err != nil {
		if strings.HasPrefix(err.Error(), "json: unknown field ") {
			return "unknown-field"
		}
		return "not-json"
	}
	if len(bytes.TrimSpace(line[dec.InputOffset():])) != 0 {
		return "not-json"
	}
	return ""
}

func marshalLine(v interface{}) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		b = []byte(`{"ok":false,"camera":"","error":"internal","detail":"panic","elapsed_ms":0}`)
	}
	return append(b, '\n')
}
