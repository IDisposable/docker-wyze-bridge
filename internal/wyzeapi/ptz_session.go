package wyzeapi

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// A PTZ press on a Pan camera is a hold, not a click: the camera keeps turning
// until it is told to stop. The old behaviour relied on a second, fresh TUTK
// session (P2P discovery + DTLS handshake + AV login + auth) opened *after* the
// release to deliver that stop. On the constrained home uplink that a camera is
// reachable through, discovery is a 5 s hole-punching flood sent to a camera that
// is simultaneously serving go2rtc's video session; the STOP attempt routinely
// timed out with "discovery timeout" before a single PTZ frame was written, and
// the camera ran into its end stop. The fix keeps one live control connection per
// camera (held open through the release) and sends the stop over that same
// connection, so a stop never depends on fresh hole-punching succeeding.
//
// Holding a connection open indefinitely would be its own hazard, so the hold is
// bounded twice: by a pin window (PTZ_SESSION_HOLD) that closes an idle
// connection, and by a maximum age (ptzSessionMaxAge) after which the connection
// is redialled. On top of that, every movement arms an auto-stop timer
// (PTZ_AUTO_STOP) that fires a stop on the live connection even if the operator,
// Home Assistant, or the browser never sends one. The dwell bounds how far a
// single press can move a camera no matter what happens to the release path.
const (
	// ptzAutoStopEnv bounds how long one PTZ press may keep the camera moving.
	// The auto-stop rides the same live control connection as the movement, so it
	// does not need fresh P2P hole-punching to be delivered.
	ptzAutoStopEnv = "PTZ_AUTO_STOP"
	// ptzSessionHoldEnv is how long an idle live control connection is kept open
	// so a release (or the next press) can reuse it. 0 closes it immediately,
	// which restores the pre-fix behaviour of one short session per action.
	ptzSessionHoldEnv = "PTZ_SESSION_HOLD"

	ptzAutoStopDefault    = 1500 * time.Millisecond
	ptzAutoStopMax        = 4 * time.Second
	ptzSessionHoldDefault = 3 * time.Second
	ptzSessionHoldMax     = 30 * time.Second

	// ptzWarmStopGrace keeps a connection pinned a little past the auto-stop
	// deadline so the timer is guaranteed to find a live connection instead of
	// racing the idle-close.
	ptzWarmStopGrace = 500 * time.Millisecond

	// ptzSessionMaxAge caps how long one connection may be reused. go2rtc
	// retransmits an unanswered IOCtrl frame once a second and the camera keeps a
	// session slot until its own timeout expires, so an unbounded shared channel
	// is not safe: the age cap forces an occasional clean redial, which also drops
	// any stale sequence state on the camera side.
	ptzSessionMaxAge = 45 * time.Second

	// ptzStopQueueDrain is how long the camera's motor needs to settle before the
	// auto-stop frame is written. It only applies to a fresh redial (the warm path
	// sends immediately), and it is what keeps a redial from re-dialling over the
	// tail of the movement it is trying to stop.
	ptzStopQueueDrain = 250 * time.Millisecond
)

// ptzNopLogger is what ptzLog returns for a nil Client, so the session code can
// log unconditionally.
var ptzNopLogger = zerolog.Nop()

// PTZAutoStop describes the outcome of one auto-stop dwell: a stop the bridge
// sent by itself because a movement was not followed by a release.
type PTZAutoStop struct {
	CameraName string
	Attempt    string
	Dwell      time.Duration
	Delivery   PTZDelivery
	Err        error
}

// SetPTZAutoStopObserver registers a callback for auto-stops the bridge decided
// on its own. The MQTT layer republishes them on command/status so an operator
// can tell a camera that stopped because of the dwell from one that stopped
// because a release arrived. Setting nil clears it. Safe to call any time.
func (c *Client) SetPTZAutoStopObserver(fn func(PTZAutoStop)) {
	if c == nil {
		return
	}
	c.ptzMu.Lock()
	defer c.ptzMu.Unlock()
	c.onPTZAutoStop = fn
}

func (c *Client) notifyPTZAutoStop(result PTZAutoStop) {
	if c == nil {
		return
	}
	c.ptzMu.Lock()
	fn := c.onPTZAutoStop
	c.ptzMu.Unlock()
	if fn == nil {
		return
	}
	go fn(result)
}

// ptzSession is one live TUTK control connection plus its hold window and its
// pending auto-stop timer. Everything about a single camera's control plane is
// guarded by mu: go2rtc's WriteAndWaitIOCtrl retransmits an unanswered frame
// every second and matches the first reply on a shared channel, so two PTZ
// operations in flight on one connection would steal each other's acknowledgements.
type ptzSession struct {
	conn     ptzConn
	created  time.Time
	pinUntil time.Time
	timer    *time.Timer // idle close for the current pin window
	auto     *time.Timer // the pending dwell stop

	// armedDwell is the dwell length that armed the pending stop, kept so the
	// trace record reports what was actually waited for even if the setting is
	// changed or re-read meanwhile.
	armedDwell time.Duration

	// autoID is a generation counter. Cancelling a dwell bumps it, so a timer
	// that had already fired and is queued behind an in-flight operation on mu
	// cancels itself instead of delivering a late stop.
	autoID  int
	armed   bool
	pending *ptzTrace

	mu     sync.Mutex
	cam    CameraInfo
	client *Client
}

// ptzSessionFor returns the live control session for a camera, creating it on
// demand. The map key is the camera MAC (already validated by the capability
// gate) because a PTZ camera can be re-discovered with a different LAN IP, and
// the connection is only reusable while the camera itself is the same.
func (c *Client) ptzSessionFor(mac string) *ptzSession {
	key := strings.ToUpper(strings.TrimSpace(mac))
	c.ptzMu.Lock()
	defer c.ptzMu.Unlock()
	if c.ptzSessionsMap == nil {
		c.ptzSessionsMap = make(map[string]*ptzSession)
	}
	session, ok := c.ptzSessionsMap[key]
	if !ok {
		session = &ptzSession{created: time.Now(), client: c}
		c.ptzSessionsMap[key] = session
	}
	return session
}

// DropPTZSession retires a camera's warm control connection and any dwell stop
// still queued for it, reporting whether there was a session to retire. Safe on a
// nil client and a no-op when the camera never had a PTZ session, so lifecycle
// paths can call it without deciding first whether the camera does PTZ at all.
func (c *Client) DropPTZSession(mac string) bool {
	if c == nil {
		return false
	}
	return c.dropPTZSession(mac)
}

// dropPTZSession closes the live connection for a camera that went offline, so
// the bridge does not hold a dead slot and the next discovery gets a fresh one.
func (c *Client) dropPTZSession(mac string) bool {
	key := strings.ToUpper(strings.TrimSpace(mac))
	c.ptzMu.Lock()
	session := c.ptzSessionsMap[key]
	if session != nil {
		delete(c.ptzSessionsMap, key)
	}
	c.ptzMu.Unlock()
	if session == nil {
		return false
	}
	session.mu.Lock()
	session.close()
	// A camera that went offline must not keep a queued dwell stop either; the
	// generation bump makes an already-fired timer cancel itself.
	session.disarm()
	session.mu.Unlock()
	return true
}

// live reports whether the session has a connection that can be reused right
// now. Callers hold mu.
func (s *ptzSession) live(now time.Time) (ptzConn, bool) {
	if s.conn == nil {
		return nil, false
	}
	if now.Sub(s.created) > ptzSessionMaxAge {
		// Past the maximum age the TUTK session is no longer trusted; retire it here
		// so the next operation dials a fresh channel instead of reusing a stale one.
		s.close()
		return nil, false
	}
	if now.Before(s.pinUntil) {
		return s.conn, true
	}
	// The pin window expired. Close it now rather than leaving the camera-side
	// session slot open: go2rtc has no AV-level logout, so only our Close and the
	// camera's own timeout free it.
	s.close()
	return nil, false
}

// pin extends the window during which the connection may be reused, and
// (re)schedules the idle close so an abandoned connection cannot linger forever.
func (s *ptzSession) pin(hold time.Duration, now time.Time) {
	if hold <= 0 || s.conn == nil {
		return
	}
	until := now.Add(hold)
	if until.After(s.pinUntil) {
		s.pinUntil = until
	}
	s.scheduleIdleLocked()
}

// scheduleIdleLocked arms the idle-close timer for the current pin window. Only
// ever called with mu held (pin, arm and the timer callback itself), so the
// window cannot be extended out from under it without the timer re-arming.
func (s *ptzSession) scheduleIdleLocked() {
	if s.conn == nil {
		return
	}
	d := time.Until(s.pinUntil)
	if d < 0 {
		d = 0
	}
	if s.timer == nil {
		s.timer = time.AfterFunc(d, s.closeIdle)
		return
	}
	s.timer.Reset(d)
}

// closeIdle closes a connection whose pin window has expired. It takes mu, so it
// can never interrupt an operation in flight; when it finds the connection pinned
// again (the normal case: a movement pinned past its auto-stop deadline) it just
// re-arms for the new window.
func (s *ptzSession) closeIdle() {
	s.mu.Lock()
	now := time.Now()
	if s.conn != nil && !now.Before(s.pinUntil) {
		s.close()
	} else {
		s.scheduleIdleLocked()
	}
	s.mu.Unlock()
}

// arm schedules the auto-stop. Callers hold mu. The pin window is stretched past
// the dwell so the timer is guaranteed to find a live connection: this is the
// whole point of the change, the stop must not need a fresh hole-punch.
func (s *ptzSession) arm(cam CameraInfo, dwell time.Duration, trace *ptzTrace, now time.Time) {
	if dwell <= 0 || s.conn == nil {
		return
	}
	s.cam = cam
	s.pending = trace
	s.armed = true
	s.armedDwell = dwell
	s.autoID++
	s.pin(dwell+ptzWarmStopGrace, now)
	if s.auto != nil {
		s.auto.Stop()
	}
	id := s.autoID
	s.auto = time.AfterFunc(dwell, func() { s.runAutoStop(id) })
}

// disarm cancels a pending auto-stop. Callers hold mu. The generation is bumped
// even when the timer has already fired, which is the common case for a manual
// STOP: the operator wins over the pending dwell, and an explicit STOP must never
// be undone by a dwell timer that beat it to the punch.
func (s *ptzSession) disarm() {
	s.armed = false
	s.pending = nil
	s.armedDwell = 0
	s.autoID++
	if s.auto != nil {
		s.auto.Stop()
		s.auto = nil
	}
}

// close releases the connection. Callers hold mu, and it is idempotent.
//
// A pending dwell stop deliberately survives a closed connection: the whole point
// of the dwell is to stop the camera when a release goes missing, so if the warm
// connection dies mid-operation (which is exactly when a STOP attempt fails) the
// timer still has to run and will reconnect to land the stop.
func (s *ptzSession) close() {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.pinUntil = time.Time{}
	if s.conn == nil {
		return
	}
	conn := s.conn
	s.conn = nil
	_ = conn.Close()
}

// runAutoStop is the dwell timer. It re-checks its own generation under mu, so an
// explicit STOP (which bumped the generation) or a replacement press (which
// re-armed a new timer) retires this one without writing anything.
func (s *ptzSession) runAutoStop(id int) {
	c := s.client
	s.mu.Lock()
	if !s.armed || s.autoID != id {
		s.mu.Unlock()
		return
	}
	s.armed = false
	cam := s.cam
	movement := s.pending
	s.pending = nil
	trace := newPTZAutoStopTrace(cam, movement)
	dwell := s.armedDwell

	// The stop is sent on this same connection when it is still live. If the pin
	// window lapsed (a slow Home Assistant follow-up, or a dwell longer than the
	// hold window), reconnect once. A fresh dial is the last case where the bridge
	// will open a TUTK session while the camera is still moving, so give the
	// motor's UDP tail a moment to drain before hole-punching again.
	warm := false
	if _, warm = s.live(time.Now()); !warm {
		s.close()
		time.Sleep(ptzStopQueueDrain)
	}
	deliveryMode := PTZDetailAutoStopWarm
	if !warm {
		deliveryMode = PTZDetailAutoStopRedial
	}
	trace.stage(PTZStageAutoStop, true, deliveryMode, time.Now())
	opts := &ptzControlOptions{
		trace:          trace,
		command:        ptzMoveAction,
		retryDiscovery: true,
		isStop:         true,
		isAutoStop:     true,
		hold:           c.ptzSessionHold(),
	}
	err := c.ptzControlLocked(s, cam, opts, func(conn ptzConn) error {
		return sendPTZMove(conn, 0, 0, opts, trace)
	})
	trace.result(err)
	s.mu.Unlock()

	delivery := PTZDeliveryAcknowledged
	if err != nil {
		delivery = PTZDeliveryForError(err)
	}
	c.ptzLog().Info().
		Str("component", "ptz").
		Str("camera", cam.Name).
		Str("attempt", trace.attempt).
		Str("delivery", string(delivery)).
		Dur("dwell", dwell).
		Msg("PTZ auto-stop dwell fired")
	if delivery == PTZDeliveryAcknowledged {
		return
	}
	c.notifyPTZAutoStop(PTZAutoStop{
		CameraName: cam.Name,
		Attempt:    trace.attempt,
		Dwell:      dwell,
		Delivery:   delivery,
		Err:        err,
	})
}

// ptzAutoStop returns the configured dwell, defaulting to 1.5 s and clamping to
// ptzAutoStopMax. A value at the clamp logs a warning: an operator who asks for a
// 30 s jog needs to understand that a lost release then costs the camera 30 s of
// travel, which on a Pan camera can mean the end stop.
func (c *Client) ptzAutoStop() time.Duration {
	return parsePTZDuration(c.ptzLog(), ptzAutoStopEnv, ptzAutoStopDefault, ptzAutoStopMax)
}

// PTZAutoStopDwell reports the dwell the PTZ layer will apply to the next
// movement, defaults / floor / ceiling already applied. Surfaces that describe
// the behaviour to an operator (the WebUI pan/tilt copy) use this rather than
// duplicating the env-var rules.
func PTZAutoStopDwell() time.Duration {
	return parsePTZDuration(&ptzNopLogger, ptzAutoStopEnv, ptzAutoStopDefault, ptzAutoStopMax)
}

// ptzSessionHold returns the configured idle hold window. 0 means "close the
// connection as soon as the action is done" (the pre-fix behaviour).
func (c *Client) ptzSessionHold() time.Duration {
	return parsePTZDuration(c.ptzLog(), ptzSessionHoldEnv, ptzSessionHoldDefault, ptzSessionHoldMax)
}

// ptzLog returns the client logger used for PTZ session diagnostics. Every
// Client comes from NewClient (tests set log: zerolog.Nop()), so the writer is
// always configured; the nil-receiver guard keeps the auto-stop goroutine safe.
func (c *Client) ptzLog() *zerolog.Logger {
	if c == nil {
		return &ptzNopLogger
	}
	return &c.log
}

// parsePTZDuration reads a duration setting with a bounded maximum. Accepted
// forms are a bare number of seconds ("1.5") or a Go duration ("1500ms", "2s").
// Invalid input keeps the default; an oversized value is clamped.
func parsePTZDuration(log *zerolog.Logger, key string, def, max time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	value, err := parsePTZSeconds(raw)
	if err != nil {
		log.Warn().Str("component", "ptz").Str("setting", key).Str("value", raw).
			Str("expected", "Go duration or seconds, e.g. 1.5s or 1500ms").
			Msg("invalid PTZ setting, using default")
		return def
	}
	if value < 0 {
		log.Warn().Str("component", "ptz").Str("setting", key).Dur("value", value).
			Msg("negative PTZ setting, using default")
		return def
	}
	if value > max {
		log.Warn().Str("component", "ptz").Str("setting", key).Dur("requested", value).Dur("clamped", max).
			Msg("PTZ setting exceeds the supported maximum, clamped")
		return max
	}
	if value == 0 {
		return 0
	}
	// Sub-frame values are meaningless over this transport; the minimum is the
	// camera's own response timeout granularity.
	if value < 50*time.Millisecond {
		value = 50 * time.Millisecond
	}
	return value
}

func parsePTZSeconds(raw string) (time.Duration, error) {
	if _, err := strconv.ParseFloat(raw, 64); err == nil {
		seconds, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return 0, err
		}
		return time.Duration(seconds * float64(time.Second)), nil
	}
	return time.ParseDuration(raw)
}
