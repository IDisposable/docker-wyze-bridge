// gdm_session.go: a short-lived Gwell session used only for night-vision
// control.
//
// Why: the Gwell P2P server answers settings traffic (0xB7 read, 0xAE
// write) only on the account's NEWEST session. Older sessions keep
// streaming but get no ACK. So control does not ride a video session: it
// opens its own, does connect -> certify -> initInfo (the Session code,
// with a quiet logger), then drives gdmControl from its own read loop on
// its own UDP socket. One control session addresses every camera the
// account lists in 0xA7; each job names its camera and is refused unless
// exactly one listed device carries that name. Jobs for different cameras
// run at the same time (up to MaxControlJobs; see gdm_control.go).
//
// Threading: OpenControlSession runs the handshake on the caller's
// goroutine, bounded by HandshakeTimeout and ctx (both close the socket,
// which ends any blocked read). After that one goroutine (loop) owns the
// socket's reads, every send, every sqnum and the gdmControl; callers
// only hand jobs over (gdmControl.controlJob), from any number of
// goroutines. Close closes the socket; the loop sees the read error, fails
// every active and queued job (session-lost) and exits. A panic in the loop is recovered.
//
// Nothing here logs: the handshake's own log lines carry session and
// device IDs, so they go to a discard logger.
package gwell

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"
)

// ControlSessionConfig configures OpenControlSession.
type ControlSessionConfig struct {
	Token      *AccessToken
	ServerAddr string // required: control never runs server discovery

	// No cached device list on purpose (unlike SessionConfig.Devices):
	// initInfo must get this session's own 0xA7,
	// and every job's exact device match runs against that list. A
	// skipped 0xA7 fails the open (session-lost/handshake), nothing sent.

	HandshakeTimeout time.Duration // whole connect+certify+initInfo
}

// ErrControlHandshake is returned (wrapped) for every open failure. Its
// text never carries IDs or addresses.
var ErrControlHandshake = errors.New("control session handshake failed")

// ControlHandshakeError is the open failure, with the stage that failed:
// "connect", "certify" or "initinfo" (a fixed word, never server text).
// errors.Is(err, ErrControlHandshake) holds for it.
type ControlHandshakeError struct{ Stage string }

func (e *ControlHandshakeError) Error() string {
	return ErrControlHandshake.Error() + " (" + e.Stage + ")"
}

func (e *ControlHandshakeError) Unwrap() error { return ErrControlHandshake }

func handshakeFailed(stage string) error { return &ControlHandshakeError{Stage: stage} }

// ControlSession is one open control session.
type ControlSession struct {
	conn    net.Conn
	ctl     *gdmControl
	devices []DeviceInfo

	done      chan struct{} // closed when the loop has exited
	closeOnce sync.Once
}

// OpenControlSession performs the handshake and starts the read loop.
func OpenControlSession(ctx context.Context, cfg ControlSessionConfig) (*ControlSession, error) {
	if cfg.Token == nil || cfg.ServerAddr == "" {
		return nil, handshakeFailed("connect")
	}
	if err := ctx.Err(); err != nil {
		return nil, handshakeFailed("connect")
	}
	s := NewSession(SessionConfig{Token: cfg.Token, ServerAddr: cfg.ServerAddr, DeviceName: "control"})
	s.logf = func(string, ...any) {}
	if err := s.connect(); err != nil {
		s.Close()
		return nil, handshakeFailed("connect")
	}
	// The deadline closes the socket, not the Session: the handshake
	// goroutine (this one) is the only one that touches s.
	conn := s.conn
	timeout := cfg.HandshakeTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	timer := time.AfterFunc(timeout, func() { conn.Close() })
	stopCtx := context.AfterFunc(ctx, func() { conn.Close() })
	stage := "certify"
	err := s.certify()
	if err == nil && s.certResult != nil {
		stage = "initinfo"
		err = s.initInfo()
	}
	fired := !timer.Stop()
	cancelled := !stopCtx()
	if err != nil || fired || cancelled || s.certResult == nil {
		s.Close()
		return nil, handshakeFailed(stage)
	}
	routingID := s.routingSessionID
	if routingID == 0 {
		routingID = s.certResult.SessionID
	}
	env := gdmEnv{
		send: func(b []byte) {
			_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = conn.Write(b) // a failed send is never retried
		},
		nextSqnum: s.nextSqnum,
		sessKey:   s.certResult.SessionKey,
		pwdKey:    s.pwdKey,
		routingID: routingID,
		termID:    cfg.Token.AccessID,
	}
	return startControlSession(conn, env, s.devices, time.Now), nil
}

// startControlSession arms a controller on an already-handshaken conn
// and starts its read loop. Tests call it with a fake conn.
func startControlSession(conn net.Conn, env gdmEnv, devices []DeviceInfo, now func() time.Time) *ControlSession {
	cs := &ControlSession{
		conn:    conn,
		ctl:     newGDMControl(now),
		devices: append([]DeviceInfo(nil), devices...),
		done:    make(chan struct{}),
	}
	cs.ctl.arm(env) // before the loop starts: the loop then owns ctl
	go cs.loop()
	return cs
}

// loop is the only goroutine that reads the socket or touches ctl's
// session-side state.
func (cs *ControlSession) loop() {
	defer close(cs.done)
	defer cs.ctl.shutdown()
	defer cs.conn.Close()
	defer func() { _ = recover() }() // runs first: shutdown still follows
	buf := make([]byte, 65536)
	for {
		_ = cs.conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		n, err := cs.conn.Read(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				cs.ctl.tick()
				continue
			}
			return // closed or broken: the session is over
		}
		if cs.ctl.wants(buf[:n]) {
			cs.ctl.onDatagram(buf[:n])
		}
		cs.ctl.tick()
	}
}

// Control runs one job for the device whose Name is device (the camera
// ID). It is refused with device-not-exact unless exactly one listed
// device carries that name. ctx bounds the wait. Safe to call from
// several goroutines at once; jobs for different devices overlap. The
// caller keeps to one job per device at a time.
func (cs *ControlSession) Control(ctx context.Context, device string, req ControlRequest, opt ControlOptions) ControlResult {
	d, exact := selectTargetDevice(cs.devices, device)
	return cs.ctl.controlJob(ctx, req, func(j *gdmJob) {
		j.opt, j.hasDst, j.dst, j.exact = opt, true, d.TID, exact
	})
}

// Alive reports whether the session can still take jobs.
func (cs *ControlSession) Alive() bool { return cs.ctl.usable() }

// Close ends the session and waits (bounded) for its loop to exit. Safe
// to call more than once and from any goroutine.
func (cs *ControlSession) Close() {
	cs.closeOnce.Do(func() { cs.conn.Close() })
	select {
	case <-cs.done:
	case <-time.After(2 * time.Second):
	}
}
