package main

// ctlbroker.go: night-vision control on a short, dedicated Gwell session.
//
// DESIGN NOTE
//
// Why: the Gwell P2P server answers settings traffic (0xB7 read, 0xAE
// write) only on the account's NEWEST session. A video session stops
// getting ACKs as soon as anything newer opens (another camera's
// reconnect, the Wyze app). So control never rides a video session: the
// broker opens its own (gwell.ControlSession), uses it, and closes it.
//
// What runs in parallel and what is serialised:
//   - One request at a time per camera: the registry's per-camera sem
//     (control.go).
//   - Requests for different cameras run at the same time. Each request
//     runs its jobs (a get; a set's read+write; each confirming re-read)
//     one after another, and every job is a user of the shared session
//     (ctlSess.users) while it runs. Jobs of different cameras overlap
//     on that session, reads included: gwell matches every whole reply to
//     its job by sqnum, and drops a reply that matches no running job
//     (gwell gdm_control.go). The 0xB7 and its reply, the 0xAE and its
//     reply, the confirm delay, the re-read spacing and every timeout run
//     side by side, so N cameras take about as long as one.
//   - At most ONE control session exists at any moment, and it serves
//     every camera (one session lists every Duo on the account). A new
//     one is opened only when none is open, opening or closing. Requests
//     that need a fresh session while one is being opened wait for that
//     open and then share the new session; requests that find the current
//     session retired wait until its last job has ended and it has closed.
//   - Handshakes: a control session's connect+certify+initInfo runs under
//     connectMu, the same lock the video sessions' handshakes take. It is
//     held for the handshake only, never across a read, write or confirm
//     wait, so a stream reconnect waits at most one handshake
//     (ctlHandshakeTimeout) behind control.
//   - Handshake spacing: the server gives a new session no device list
//     (initInfo fails, session-lost/handshake) if it opens within about 15
//     s of the previous one on the account. Opens 7-14 s after the
//     previous open failed; 17-23 s worked. Whether that clock starts at
//     the previous handshake or at the previous session's close is not
//     known, so before a control handshake the broker waits until BOTH
//     ctlHandshakeGap has passed since the start of the latest handshake
//     of any kind in this process (control, failed or not, and video:
//     streamStarting) AND ctlCloseGap has passed since the last control
//     session closed. The wait holds neither connectMu nor broker.mu; the
//     gap is re-checked under connectMu (locked) and, if a video handshake
//     slipped in meanwhile, the opener lets the lock go and waits again.
//     Every wait is bounded by the request ctx and by shutdown.
//
// Lock order: registry sem -> connectMu -> broker.mu. broker.mu is never
// held across a blocking call (open, Close, a job, a sleep). streamCamera
// takes broker.mu (streamStarting) while it holds connectMu; nothing that
// holds broker.mu ever waits for connectMu.
//
// Session lifetime: a session is retired (takes no new jobs) when it is
// ctlMaxAge old, when a video session starts a handshake (that one
// becomes newest), when a job shows it was superseded, or when it died.
// A retired session is closed as soon as its last running job ends; it is
// never closed under a running job except by shutdown. Max age therefore
// only stops new jobs: jobs already running on the session finish there,
// and a request between two jobs (waiting for its next confirm read) runs
// its next job on the fresh session. A no-reply read keeps its session
// for its retry (the request holds it as a user in between) unless the
// session was retired meanwhile; then the retry runs on the fresh
// session. An unused session is closed after ctlIdleClose with no job
// (20 s: a button click's parallel sets, their ~15 s of confirm reads
// and the status get that follows share one session).
//
// Timeouts: spacing wait up to ctlHandshakeGap (more only if video
// handshakes keep coming), token fetch ctlTokenTimeout (and the request
// ctx), connect-lock wait ctlLockWait (-> busy/lock-wait), handshake
// ctlHandshakeTimeout (-> session-lost/handshake), each read 8 s (4 s for
// a confirming re-read), the write's ACK+0xAF 6 s; the whole request is
// capped by controlGetCap / controlSetCap (control.go; the worst cases
// are worked out at controlGetCap). Any fresh session
// mid-request (a retried read, the confirm reads after a superseded
// write) pays the spacing wait too, so such a confirm read can land after
// the 15 s confirm window; it is still used (one read), and the request
// cap still bounds it.
//
// Retry rules (superseded = a read got no ACK, the write got no ACK, or
// the session died). They apply to each request on its own, however many
// share the session:
//   - A read (a get, or a set's read-first) that was superseded is
//     retried ONCE on a fresh session. A second failure is returned.
//   - A read that was ACKed but not answered (no-reply) is retried ONCE
//     on the same session (keepForRetry says when it moves instead).
//   - Reads of different cameras are in flight together, so when the
//     session is superseded each request waits out one read wait (its
//     own), never one per camera, and their retries share the one fresh
//     session.
//   - The 0xAE is sent at most once per set and never retried. After it
//     went out, the set is confirmed by re-reads (3 s after the reply,
//     then every 3 s, for 15 s); if the session was superseded they run
//     on a fresh session. Value seen -> ok confirmed. Not seen -> the
//     original outcome (unconfirmed, or accepted unknown), and control.go
//     sets the write-pending hold for that camera.
//   - A failed handshake (session-lost/handshake) is retried ONCE, after
//     the spacing wait, if the request's remaining time covers that wait
//     plus ctlTokenTimeout + ctlHandshakeTimeout; otherwise it is returned.
//     Nothing is sent on a failed open, so this is safe for a set. When an
//     open fails, the requests that were waiting for it each open again
//     (one handshake at a time, spaced) under their own retry rule.
//
// Assumption: one control session, certified with the token minted for
// whichever camera's request opened it, serves every Duo on the account;
// the 0xAE's term_id is that token's AccessID even when the job targets
// another camera. If that ever fails, key the session by the token's
// camera and close it before serving another camera (still never two
// sessions at once).
//
// Write budget: gwell refuses to send the 0xAE unless the request ctx
// has at least gdmMinWriteBudget (ACK/0xAF wait + the confirm window,
// 21 s; ctlMinWriteBudget here) left; otherwise the set fails
// internal/timeout with accepted "no".
//
// Logging: one line per control session open (with the spacing wait, if
// any) or failed open attempt (with the stage that failed: token, connect,
// certify or initinfo, when known) and close, with a reason and duration
// only. Never IDs, tokens or addresses.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
)

const (
	ctlTokenTimeout     = 5 * time.Second
	ctlLockWait         = 20 * time.Second
	ctlHandshakeTimeout = 10 * time.Second
	ctlIdleClose        = 20 * time.Second
	ctlMaxAge           = 60 * time.Second
	ctlHandshakeGap     = 18 * time.Second                // since the latest handshake start (any kind)
	ctlCloseGap         = 12 * time.Second                // since the last control session closed
	ctlReadWait         = 8 * time.Second                 // gwell gdmReadWait
	ctlWriteWait        = 6 * time.Second                 // gwell gdmAEReplyWait
	ctlMinWriteBudget   = ctlWriteWait + ctlConfirmWindow // gwell gdmMinWriteBudget
	ctlConfirmDelay     = 3 * time.Second
	ctlConfirmSpacing   = 3 * time.Second
	ctlConfirmWindow    = 15 * time.Second
	ctlConfirmReadWait  = 4 * time.Second
	ctlCloseWait        = 3 * time.Second // shutdown waits this long for a close
)

// connLock is a mutex that can also be acquired with a deadline.
type connLock struct{ ch chan struct{} }

func newConnLock() *connLock { return &connLock{ch: make(chan struct{}, 1)} }

func (l *connLock) Lock()   { l.ch <- struct{}{} }
func (l *connLock) Unlock() { <-l.ch }

func (l *connLock) LockCtx(ctx context.Context) error {
	select {
	case l.ch <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ctlConn is one open control session (gwell.ControlSession, or a fake).
type ctlConn interface {
	Control(ctx context.Context, device string, req gwell.ControlRequest, opt gwell.ControlOptions) gwell.ControlResult
	Alive() bool
	Close()
}

// ctlOpenFunc opens a control session; camID picks the shim token. It
// calls locked once it holds the connect lock, just before the handshake.
// locked re-checks the handshake spacing; true means go (the broker has
// recorded the handshake start and which video handshakes came before
// this session). On false the opener must release the lock, send nothing
// and return errCtlSpacing; the broker waits and calls it again.
type ctlOpenFunc func(ctx context.Context, camID string, locked func() bool) (ctlConn, error)

var (
	errCtlShutdown  = errors.New("control shutdown")
	errCtlLockWait  = errors.New("connect lock wait")
	errCtlHandshake = errors.New("control handshake")
	errCtlSpacing   = errors.New("handshake spacing not met")
)

// ctlStageErr is a handshake failure with the stage that failed. stage is
// one of ctlStages (never error text). errors.Is(err, errCtlHandshake).
type ctlStageErr struct{ stage string }

func (e *ctlStageErr) Error() string        { return "control handshake (" + e.stage + ")" }
func (e *ctlStageErr) Is(target error) bool { return target == errCtlHandshake }

var ctlStages = map[string]bool{"token": true, "connect": true, "certify": true, "initinfo": true}

// handshakeStage is the stage word of a handshake failure, or "".
func handshakeStage(err error) string {
	var se *ctlStageErr
	if errors.As(err, &se) && ctlStages[se.stage] {
		return se.stage
	}
	var ge *gwell.ControlHandshakeError
	if errors.As(err, &ge) && ctlStages[ge.Stage] {
		return ge.Stage
	}
	return ""
}

type brokerTiming struct {
	idle, maxAge                                                 time.Duration
	confirmDelay, confirmSpacing, confirmWindow, confirmReadWait time.Duration
	// handshakeGap and closeGap space handshakes (see the design note).
	// openBudget is what one open needs once the spacing is met (token +
	// handshake); a failed open is retried only if that much is left.
	handshakeGap, closeGap, openBudget time.Duration
}

var defaultBrokerTiming = brokerTiming{
	idle: ctlIdleClose, maxAge: ctlMaxAge,
	confirmDelay: ctlConfirmDelay, confirmSpacing: ctlConfirmSpacing,
	confirmWindow: ctlConfirmWindow, confirmReadWait: ctlConfirmReadWait,
	handshakeGap: ctlHandshakeGap, closeGap: ctlCloseGap,
	openBudget: ctlTokenTimeout + ctlHandshakeTimeout,
}

type ctlSess struct {
	conn    ctlConn
	opened  time.Time
	users   int
	retired bool
	closing bool
	reason  string
	idle    *time.Timer
	gone    chan struct{} // closed once conn.Close has returned
}

type ctlBroker struct {
	open ctlOpenFunc
	t    brokerTiming
	logf func(string, ...interface{})

	ctx    context.Context // cancelled by shutdown; bounds every open
	cancel context.CancelFunc

	mu        sync.Mutex
	cur       *ctlSess      // open or closing; nil when none
	opening   chan struct{} // non-nil while an open (and its waits) runs; closed after
	gen       uint64        // bumped by streamStarting
	shut      bool
	lastHS    time.Time // start of the latest handshake, control or video
	lastClose time.Time // when the last control session's Close returned
}

func newCtlBroker(open ctlOpenFunc, t brokerTiming, logf func(string, ...interface{})) *ctlBroker {
	ctx, cancel := context.WithCancel(context.Background())
	return &ctlBroker{open: open, t: t, logf: logf, ctx: ctx, cancel: cancel}
}

func secs(d time.Duration) string { return fmt.Sprintf("%.1fs", d.Seconds()) }

// ctlFail mirrors gwell's failure shape: no values, set not accepted.
func ctlFail(req gwell.ControlRequest, err, detail string) gwell.ControlResult {
	r := gwell.ControlResult{Err: err, Detail: detail, Raw: -1, BeforeRaw: -1, Target: -1}
	if req.Op == gwell.OpSet {
		r.Accepted = "no"
	}
	return r
}

// ---------------------------------------------------------------------
// Session lifecycle
// ---------------------------------------------------------------------

func (b *ctlBroker) acquire(ctx context.Context, camID string) (*ctlSess, error) {
	for {
		b.mu.Lock()
		if b.shut {
			b.mu.Unlock()
			return nil, errCtlShutdown
		}
		if s := b.cur; s != nil {
			if !s.retired && !s.closing {
				switch {
				case !s.conn.Alive():
					s.retired, s.reason = true, "dead"
				case time.Since(s.opened) >= b.t.maxAge:
					s.retired, s.reason = true, "max-age"
				default:
					s.users++
					if s.idle != nil {
						s.idle.Stop()
						s.idle = nil
					}
					b.mu.Unlock()
					return s, nil
				}
			}
			if s.users == 0 {
				b.startCloseLocked(s)
			}
			gone := s.gone
			b.mu.Unlock()
			select {
			case <-gone:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if w := b.opening; w != nil {
			b.mu.Unlock()
			select {
			case <-w:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		w := make(chan struct{})
		b.opening = w
		b.mu.Unlock()

		conn, gen, err := b.openSpaced(ctx, camID)

		b.mu.Lock()
		b.opening = nil
		close(w)
		if err == nil && b.shut {
			b.mu.Unlock()
			conn.Close()
			return nil, errCtlShutdown
		}
		if err != nil {
			b.mu.Unlock()
			return nil, err
		}
		s := &ctlSess{conn: conn, opened: time.Now(), users: 1, gone: make(chan struct{})}
		if b.gen != gen {
			// A video handshake started after this one: it is newer.
			s.retired, s.reason = true, "stream-reconnect"
		}
		b.cur = s
		b.mu.Unlock()
		return s, nil
	}
}

// readyAtLocked is when the handshake spacing allows the next control
// handshake (zero: now).
func (b *ctlBroker) readyAtLocked() time.Time {
	var t time.Time
	if !b.lastHS.IsZero() {
		t = b.lastHS.Add(b.t.handshakeGap)
	}
	if !b.lastClose.IsZero() {
		if c := b.lastClose.Add(b.t.closeGap); c.After(t) {
			t = c
		}
	}
	return t
}

func (b *ctlBroker) readyAt() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.readyAtLocked()
}

// openSpaced opens a session once the handshake spacing allows it,
// retrying a failed handshake once (spaced again) if the request has the
// time. It logs the outcome of every attempt. gen is b.gen as of the
// successful handshake's start.
func (b *ctlBroker) openSpaced(ctx context.Context, camID string) (ctlConn, uint64, error) {
	for attempt := 1; ; attempt++ {
		var (
			conn   ctlConn
			gen    uint64
			err    error
			waited time.Duration
			start  time.Time
		)
		for {
			ws := time.Now()
			if !sleepUntil(ctx, b.ctx, b.readyAt()) {
				err = errCtlShutdown
				if b.ctx.Err() == nil {
					err = ctx.Err()
				}
			}
			waited += time.Since(ws)
			start = time.Now()
			if err != nil {
				break
			}
			conn, gen, err = b.openOnce(ctx, camID)
			if !errors.Is(err, errCtlSpacing) {
				break
			}
			// A video handshake slipped in before the lock: wait again.
			err = nil
		}
		took := time.Since(start)
		if err == nil {
			if waited >= 50*time.Millisecond {
				b.logf("gwell-control: session open %s (spacing wait %s)", secs(took), secs(waited))
			} else {
				b.logf("gwell-control: session open %s", secs(took))
			}
			return conn, gen, nil
		}
		reason := "handshake"
		switch {
		case errors.Is(err, errCtlLockWait):
			reason = "lock-wait"
		case errors.Is(err, errCtlShutdown):
			reason = "shutdown"
		case ctx.Err() != nil:
			reason, err = "timeout", ctx.Err()
		}
		stage := ""
		if reason == "handshake" {
			if st := handshakeStage(err); st != "" {
				stage = " at " + st
			}
		}
		retry := reason == "handshake" && attempt == 1 && b.retryFits(ctx)
		more := ""
		if retry {
			more = ", retrying"
		}
		b.logf("gwell-control: session open failed (%s)%s %s%s", reason, stage, secs(took), more)
		if !retry {
			return nil, 0, err
		}
	}
}

// retryFits: the request has time for the spacing wait plus one open.
func (b *ctlBroker) retryFits(ctx context.Context) bool {
	if ctx.Err() != nil || b.ctx.Err() != nil {
		return false
	}
	dl, ok := ctx.Deadline()
	if !ok {
		return true
	}
	wait := time.Until(b.readyAt())
	if wait < 0 {
		wait = 0
	}
	return time.Until(dl) >= wait+b.t.openBudget
}

// openOnce runs the opener once. locked runs under the connect lock: it
// re-checks the spacing and, if met, records this handshake's start and
// reads gen. A video handshake that started before it is older than this
// session; one that bumps gen after it (between the handshake and b.cur
// being set) is newer, and this session must not take new jobs.
func (b *ctlBroker) openOnce(ctx context.Context, camID string) (ctlConn, uint64, error) {
	var gen uint64
	locked := func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		now := time.Now()
		if now.Before(b.readyAtLocked()) {
			return false
		}
		b.lastHS = now
		gen = b.gen
		return true
	}
	conn, err := b.openSafe(ctx, camID, locked)
	return conn, gen, err
}

// openSafe runs the opener bounded by ctx and by shutdown, with panics
// contained.
func (b *ctlBroker) openSafe(ctx context.Context, camID string, locked func() bool) (conn ctlConn, err error) {
	octx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(b.ctx, cancel)
	defer stop()
	defer func() {
		if p := recover(); p != nil {
			conn, err = nil, errCtlHandshake
		}
	}()
	conn, err = b.open(octx, camID, locked)
	if err == nil && conn == nil {
		err = errCtlHandshake
	}
	if err != nil && b.ctx.Err() != nil {
		err = errCtlShutdown
	}
	return conn, err
}

// release drops one user; an unused session is closed now if retired,
// else after the idle period.
func (b *ctlBroker) release(s *ctlSess) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s.users--
	if s.users > 0 || s.closing {
		return
	}
	if s.retired || b.shut {
		b.startCloseLocked(s)
		return
	}
	s.idle = time.AfterFunc(b.t.idle, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if s.users == 0 && !s.closing {
			s.retired, s.reason = true, "idle"
			b.startCloseLocked(s)
		}
	})
}

// retire stops s from taking new jobs; it closes once unused.
func (b *ctlBroker) retire(s *ctlSess, reason string) {
	b.mu.Lock()
	if !s.retired {
		s.retired, s.reason = true, reason
	}
	b.mu.Unlock()
}

// startCloseLocked closes s off the lock. b.cur stays s until the close
// has returned, so no new session can overlap it.
func (b *ctlBroker) startCloseLocked(s *ctlSess) {
	if s.closing {
		return
	}
	s.closing = true
	if s.reason == "" {
		s.reason = "closed"
	}
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	reason, age := s.reason, time.Since(s.opened)
	go func() {
		defer func() {
			_ = recover()
			b.mu.Lock()
			b.lastClose = time.Now()
			if b.cur == s {
				b.cur = nil
			}
			b.mu.Unlock()
			close(s.gone)
		}()
		s.conn.Close()
		b.logf("gwell-control: session closed (%s) after %s", reason, secs(age))
	}()
}

// streamStarting is called by a video session as it takes connectMu: its
// session will be the newest, so the control session is retired, and its
// handshake start counts for the control handshake spacing.
func (b *ctlBroker) streamStarting() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gen++
	b.lastHS = time.Now()
	if s := b.cur; s != nil && !s.retired && !s.closing {
		s.retired, s.reason = true, "stream-reconnect"
		if s.users == 0 {
			b.startCloseLocked(s)
		}
	}
}

// shutdown closes the session (even mid-job: those jobs fail
// session-lost) and refuses new work. Bounded; safe on nil and twice.
func (b *ctlBroker) shutdown() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.shut = true
	b.cancel()
	var gone chan struct{}
	if s := b.cur; s != nil {
		if !s.retired {
			s.retired, s.reason = true, "shutdown"
		}
		b.startCloseLocked(s)
		gone = s.gone
	}
	opening := b.opening
	b.mu.Unlock()
	t := time.NewTimer(ctlCloseWait)
	defer t.Stop()
	if gone != nil {
		select {
		case <-gone:
		case <-t.C:
			return
		}
	}
	if opening != nil {
		select {
		case <-opening:
		case <-t.C:
		}
	}
}

// ---------------------------------------------------------------------
// Requests
// ---------------------------------------------------------------------

// session acquires a session for one job. On failure it returns nil and
// the mapped acquire error.
func (b *ctlBroker) session(ctx context.Context, camID string, req gwell.ControlRequest) (*ctlSess, gwell.ControlResult) {
	s, err := b.acquire(ctx, camID)
	if err == nil {
		return s, gwell.ControlResult{}
	}
	switch {
	case errors.Is(err, errCtlLockWait):
		return nil, ctlFail(req, "busy", "lock-wait")
	case errors.Is(err, errCtlShutdown):
		return nil, ctlFail(req, "session-lost", "shutdown")
	case ctx.Err() != nil:
		return nil, ctlFail(req, "internal", "timeout")
	}
	return nil, ctlFail(req, "session-lost", "handshake")
}

// runOn runs one job on s, which the caller holds, and retires s if the
// result shows it no longer gets answers (superseded) or is gone.
func (b *ctlBroker) runOn(ctx context.Context, s *ctlSess, camID string, req gwell.ControlRequest, opt gwell.ControlOptions) gwell.ControlResult {
	r := s.conn.Control(ctx, camID, req, opt)
	if superseded(r) || !s.conn.Alive() {
		b.retire(s, "superseded")
	}
	return r
}

// job runs one job on a (possibly fresh) session. ran is false when no
// session could be had; r is then the mapped acquire error.
func (b *ctlBroker) job(ctx context.Context, camID string, req gwell.ControlRequest, opt gwell.ControlOptions) (r gwell.ControlResult, ran bool) {
	s, fail := b.session(ctx, camID, req)
	if s == nil {
		return fail, false
	}
	defer b.release(s)
	return b.runOn(ctx, s, camID, req, opt), true
}

// superseded: the result's shape says the session no longer gets
// answers (or is gone).
func superseded(r gwell.ControlResult) bool {
	switch {
	case r.Err == "read-failed" && r.Detail == "no-b7-ack":
		return true
	case r.Err == "write-unanswered" && r.Detail == "no-ae-ack":
		return true
	case r.Err == "session-lost":
		return true
	}
	return false
}

// retryRead: a read that got no value, with no 0xAE sent. no-b7-ack and
// session-lost retire the session, so the retry runs on a fresh one.
// no-reply (the server ACKed the read but no value came back) is retried
// on the same session: the first read on a fresh session has been seen
// to go unanswered (about 1 open in 10), and the next read on that
// session was answered within a second.
func (b *ctlBroker) retryRead(ctx context.Context, r gwell.ControlResult) bool {
	if ctx.Err() != nil || b.ctx.Err() != nil || r.Target >= 0 || r.Accepted == "unknown" || r.Accepted == "yes" {
		return false
	}
	if r.Err == "read-failed" {
		return r.Detail == "no-b7-ack" || r.Detail == "no-reply"
	}
	return r.Err == "session-lost"
}

// keepForRetry reports whether a no-reply read's retry may run on s, the
// session it ran on (the caller still holds s): while s is alive and not
// retired. Retired for any reason (another job showed it superseded, max
// age, a video handshake, shutdown), the retry runs on a fresh session.
func (b *ctlBroker) keepForRetry(s *ctlSess) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !s.closing && !b.shut && s.conn.Alive() && !s.retired
}

// read runs a read job (a get, or a set's read-first) under the retry
// rules: one retry, on the same session after no-reply, else on a fresh
// one.
func (b *ctlBroker) read(ctx context.Context, camID string, req gwell.ControlRequest, opt gwell.ControlOptions) gwell.ControlResult {
	var s *ctlSess // held for a same-session retry, or nil
	defer func() {
		if s != nil {
			b.release(s) // also on a panic in Control
		}
	}()
	for try := 1; ; try++ {
		if s == nil {
			var fail gwell.ControlResult
			if s, fail = b.session(ctx, camID, req); s == nil {
				return fail
			}
		}
		r := b.runOn(ctx, s, camID, req, opt)
		if try > 1 || !b.retryRead(ctx, r) {
			return r
		}
		if r.Err != "read-failed" || r.Detail != "no-reply" || !b.keepForRetry(s) {
			b.release(s)
			s = nil
		}
	}
}

// control is the whole request for one camera. It never panics.
func (b *ctlBroker) control(ctx context.Context, camID string, req gwell.ControlRequest) (res gwell.ControlResult) {
	aeTarget := -1
	defer func() {
		if p := recover(); p != nil {
			res = ctlFail(req, "internal", "panic")
			if aeTarget >= 0 {
				res.Accepted, res.Target = "unknown", aeTarget
			}
		}
	}()
	if req.Op != gwell.OpSet {
		return b.read(ctx, camID, req, gwell.ControlOptions{})
	}

	// The read-first and its retry; the 0xAE goes out at most once, from
	// whichever try got a value (a failed read sends none).
	r := b.read(ctx, camID, req, gwell.ControlOptions{WriteOnly: true})
	if r.Target >= 0 {
		aeTarget = r.Target
	}
	switch {
	case r.Err == "" && r.Accepted == "yes" && !r.Confirmed:
		miss := ctlFail(req, "unconfirmed", "value-not-seen")
		miss.Accepted, miss.Target, miss.BeforeRaw = "yes", r.Target, r.BeforeRaw
		return b.confirm(ctx, camID, r, miss)
	case r.Accepted == "unknown" && r.Target >= 0 && (r.Err == "write-unanswered" || r.Err == "session-lost"):
		// The 0xAE went out but its answer was lost (likely superseded):
		// look for the value, on a fresh session if need be.
		return b.confirm(ctx, camID, r, r)
	}
	return r
}

// confirm re-reads until w.Target shows or the window ends. It never
// sends an 0xAE. miss is returned (with the last value read) if the
// target is not seen.
func (b *ctlBroker) confirm(ctx context.Context, camID string, w, miss gwell.ControlResult) gwell.ControlResult {
	base := time.Now()
	end := base.Add(b.t.confirmWindow)
	next := base.Add(b.t.confirmDelay)
	get := gwell.ControlRequest{Op: gwell.OpGet, Lens: gwell.LensBoth}
	opt := gwell.ControlOptions{ReadWait: b.t.confirmReadWait}
	for {
		if !sleepUntil(ctx, b.ctx, next) || time.Now().After(end) {
			break
		}
		start := time.Now()
		r, _ := b.job(ctx, camID, get, opt)
		if r.Err == "" {
			miss.Raw = r.Raw
			if r.Raw == w.Target {
				return gwell.ControlResult{
					Raw: r.Raw, BeforeRaw: w.BeforeRaw, Target: w.Target, Accepted: "yes",
					Changed: w.BeforeRaw >= 0 && w.Target != w.BeforeRaw, Confirmed: true,
				}
			}
		}
		next = start.Add(b.t.confirmSpacing)
		if now := time.Now(); now.After(next) {
			next = now
		}
	}
	return miss
}

// sleepUntil waits for t; false if ctx (the request) or stop (the
// broker) ended first.
func sleepUntil(ctx, stop context.Context, t time.Time) bool {
	d := time.Until(t)
	if d <= 0 {
		return ctx.Err() == nil && stop.Err() == nil
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-tm.C:
		return true
	case <-ctx.Done():
		return false
	case <-stop.Done():
		return false
	}
}

// ---------------------------------------------------------------------
// Per-camera adapter (the registry's controller)
// ---------------------------------------------------------------------

// streamState is what the adapter needs from the camera's video session.
type streamState interface{ Streaming() bool }

// camControl gates control on the camera's own stream being up (a
// connecting stream is about to become the newest session anyway) and
// runs it through the broker. Control is keyed by the camera ID, which
// is never logged.
type camControl struct {
	stream streamState
	broker *ctlBroker
	camID  string
}

func (c *camControl) ControlReady() bool { return c.stream.Streaming() }

func (c *camControl) Control(ctx context.Context, req gwell.ControlRequest) gwell.ControlResult {
	if !c.stream.Streaming() {
		return ctlFail(req, "not-streaming", "connecting")
	}
	if c.broker == nil {
		return ctlFail(req, "not-streaming", "control-disabled")
	}
	return c.broker.control(ctx, c.camID, req)
}

// ---------------------------------------------------------------------
// Production opener
// ---------------------------------------------------------------------

type ctlDialFunc func(ctx context.Context, tok *gwell.AccessToken) (ctlConn, error)

// newCtlOpener: token (like runCamera: the camera's own, else the shared
// one) -> connect lock (bounded) -> spacing re-check -> handshake
// (bounded) -> unlock. A handshake failure carries its stage.
func newCtlOpener(token func(ctx context.Context, camID string) *gwell.AccessToken, lock *connLock, lockWait time.Duration, dial ctlDialFunc) ctlOpenFunc {
	return func(ctx context.Context, camID string, locked func() bool) (ctlConn, error) {
		tok := token(ctx, camID)
		if tok == nil {
			return nil, &ctlStageErr{stage: "token"}
		}
		lctx, cancel := context.WithTimeout(ctx, lockWait)
		err := lock.LockCtx(lctx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errCtlLockWait
		}
		defer lock.Unlock() // the handshake only
		if !locked() {
			return nil, errCtlSpacing
		}
		conn, err := dial(ctx, tok)
		if err != nil {
			if st := handshakeStage(err); st != "" {
				return nil, &ctlStageErr{stage: st}
			}
			return nil, errCtlHandshake
		}
		return conn, nil
	}
}

// shimToken fetches cameraID's token, falling back to the shared token as
// runCamera does. The fetch is bounded by ctlTokenTimeout AND by the
// request's ctx, so opening a control session never outlives the
// request cap (controlGetCap / controlSetCap).
func shimToken(client *wyzeShimClient) func(ctx context.Context, camID string) *gwell.AccessToken {
	var rt http.RoundTripper // nil: http.DefaultTransport
	if client.httpClient != nil {
		rt = client.httpClient.Transport
	}
	quick := &wyzeShimClient{baseURL: client.baseURL, httpClient: &http.Client{Timeout: ctlTokenTimeout, Transport: rt}}
	return func(ctx context.Context, camID string) *gwell.AccessToken {
		if ctx.Err() == nil {
			tctx, cancel := context.WithTimeout(ctx, ctlTokenTimeout)
			cred, err := quick.GetCameraTokenCtx(tctx, camID)
			cancel()
			if err == nil {
				if tok, err := gwell.ParseAccessToken(cred.AccessID, cred.AccessToken); err == nil {
					return tok
				}
			}
		}
		tok, _, _ := getSharedState()
		return tok
	}
}

func dialControlSession(ctx context.Context, tok *gwell.AccessToken) (ctlConn, error) {
	_, server, _ := getSharedState() // no cached devices: see ControlSessionConfig
	cs, err := gwell.OpenControlSession(ctx, gwell.ControlSessionConfig{
		Token: tok, ServerAddr: server, HandshakeTimeout: ctlHandshakeTimeout,
	})
	if err != nil {
		return nil, err
	}
	return cs, nil
}
