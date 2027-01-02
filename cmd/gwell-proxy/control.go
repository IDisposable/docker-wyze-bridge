package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

var errControlOpenPanic = errors.New("control session open panicked")

// Camera settings go over a short control session of their own
// (gwell.ControlSession), never over a video session: the P2P server
// answers settings traffic only on the account's newest session. One
// control session serves every camera on the account. It closes after
// ctlIdle with no request, and takes no new request after ctlMaxAge or
// once a video handshake starts. See DOCS/DESIGN.md 4.4.
const (
	ctlMaxAge = 60 * time.Second
	// The server answers a handshake only with the messages of the
	// account's previous one when it comes too soon: refused after 18.0 s,
	// never refused after 22.5 s. A video session in that time uses the
	// previous login.
	handshakeGap   = 23 * time.Second
	ctlCloseGap    = 12 * time.Second
	ctlOpenTimeout = 10 * time.Second

	ctlReadWait       = 8 * time.Second
	ctlWriteWait      = 6 * time.Second
	ctlConfirmReadMax = 4 * time.Second
)

// Variables so tests can shorten them.
var (
	ctlIdle          = 45 * time.Second // someone who changes one setting often changes the next
	ctlConfirmDelay  = 3 * time.Second
	ctlConfirmWindow = 15 * time.Second
)

// controlConn is the part of gwell.ControlSession the broker uses.
type controlConn interface {
	Device(name string) (uint64, error)
	ReadProWritable(ctx context.Context, tid uint64) ([]byte, error)
	Write(ctx context.Context, tid uint64, s gwell.Setting, value int) error
	ResetPosition(ctx context.Context, tid uint64) error
	Done() <-chan struct{}
	Close()
}

// errUnconfirmed is a write the camera took that no read showed in
// ctlConfirmWindow.
var errUnconfirmed = errors.New("write not confirmed by a read")

// handshakeClock spaces handshakes of any kind on the account.
type handshakeClock struct {
	mu        sync.Mutex
	last      time.Time    // start of the latest handshake
	lastClose time.Time    // close of the latest control session
	login     *gwell.Login // of the latest handshake, when it was for video
	loginAt   time.Time    // start of that handshake
}

var handshakes handshakeClock

// started notes a handshake, which ends the login of the one before.
func (c *handshakeClock) started(t time.Time) {
	c.mu.Lock()
	c.last, c.loginAt, c.login = t, t, nil
	c.mu.Unlock()
}

func (c *handshakeClock) loggedIn(l *gwell.Login) {
	c.mu.Lock()
	c.login = l
	c.mu.Unlock()
}

// share gives the login of the latest handshake, or nil when there is none
// or a new handshake can start. Its use delays the next handshake too.
func (c *handshakeClock) share(now time.Time) *gwell.Login {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.login == nil || now.Sub(c.loginAt) >= handshakeGap {
		return nil
	}
	c.last = now
	return c.login
}

func (c *handshakeClock) closed(t time.Time) {
	c.mu.Lock()
	c.lastClose = t
	c.mu.Unlock()
}

// videoReadyAt is the first time a video handshake can start.
func (c *handshakeClock) videoReadyAt() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last.Add(handshakeGap)
}

// controlReadyAt is the first time a control handshake can start.
func (c *handshakeClock) controlReadyAt() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.last.Add(handshakeGap)
	if u := c.lastClose.Add(ctlCloseGap); u.After(t) {
		t = u
	}
	return t
}

// lockHandshake waits until readyAt and takes connectMu. It returns
// false, without the lock, when done closes first.
func lockHandshake(name string, readyAt func() time.Time, done <-chan struct{}) bool {
	for {
		if wait := time.Until(readyAt()); wait > 0 {
			log.Printf("[%s] waiting %s to space handshakes", name, wait.Round(time.Second))
			select {
			case <-done:
				return false
			case <-time.After(wait):
			}
		}
		connectMu.Lock()
		// Another handshake can start during the wait.
		if time.Until(readyAt()) <= 0 {
			return true
		}
		connectMu.Unlock()
	}
}

// lockVideo takes connectMu for a video session. It gives the login to use,
// or nil for a handshake. It returns false, without the lock, when done
// closes first.
func lockVideo(name string, done <-chan struct{}) (*gwell.Login, bool) {
	for {
		// A camera that connects now gives its login when it is done.
		connectMu.Lock()
		now := time.Now()
		if l := handshakes.share(now); l != nil {
			return l, true
		}
		wait := handshakes.videoReadyAt().Sub(now)
		if wait <= 0 {
			handshakes.started(now)
			return nil, true
		}
		connectMu.Unlock()
		log.Printf("[%s] waiting %s to space handshakes", name, wait.Round(time.Second))
		select {
		case <-done:
			return nil, false
		case <-time.After(wait):
		}
	}
}

type controlBroker struct {
	// open makes a control session for the account camID is on.
	open func(ctx context.Context, camID string) (controlConn, error)
	now  func() time.Time

	mu       sync.Mutex
	sess     controlConn
	opening  chan struct{} // closed when the open in progress ends
	closing  chan struct{} // closed when a retired session has closed
	users    int
	openedAt time.Time
	retired  bool
	idle     *time.Timer
	camMu    map[string]*sync.Mutex
}

func newControlBroker(open func(ctx context.Context, camID string) (controlConn, error)) *controlBroker {
	return &controlBroker{open: open, now: time.Now, camMu: map[string]*sync.Mutex{}}
}

// openControl is the broker's open for the real P2P server. It waits
// out the handshake spacing and runs the handshake under connectMu.
func openControl(client *wyzeShimClient) func(ctx context.Context, camID string) (controlConn, error) {
	return func(ctx context.Context, camID string) (controlConn, error) {
		cred, err := client.GetCameraToken(camID)
		if err != nil {
			return nil, fmt.Errorf("get token: %w", err)
		}
		token, err := gwell.ParseAccessToken(cred.AccessID, cred.AccessToken)
		if err != nil {
			return nil, fmt.Errorf("parse token: %w", err)
		}
		if _, server, _ := getSharedState(); server == "" {
			if err := refreshDiscovery(client, camID, ctx.Done()); err != nil {
				return nil, fmt.Errorf("find P2P server: %w", err)
			}
		}
		_, server, _ := getSharedState()
		if !lockHandshake("control", handshakes.controlReadyAt, ctx.Done()) {
			return nil, ctx.Err()
		}
		defer connectMu.Unlock()
		handshakes.started(time.Now())
		started := time.Now()
		cs, err := gwell.OpenControl(ctx, gwell.ControlConfig{Token: token, ServerAddr: server, Timeout: ctlOpenTimeout})
		if err != nil {
			return nil, err
		}
		log.Printf("[control] session open in %s, %d devices", time.Since(started).Round(time.Millisecond), len(cs.Devices()))
		return cs, nil
	}
}

// videoStarting retires the control session: the video session about
// to open becomes the account's newest.
func (b *controlBroker) videoStarting() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.retireLocked("video handshake")
}

// retireLocked stops new requests on the session and closes it when no
// request uses it.
func (b *controlBroker) retireLocked(why string) {
	if b.sess == nil || b.retired {
		return
	}
	b.retired = true
	if b.closing == nil {
		b.closing = make(chan struct{})
	}
	log.Printf("[control] session retired (%s)", why)
	if b.users == 0 {
		b.closeLocked()
	}
}

// closeLocked closes the session in the background.
func (b *controlBroker) closeLocked() {
	s, done, age := b.sess, b.closing, b.now().Sub(b.openedAt)
	b.sess, b.closing, b.retired = nil, nil, false
	if b.idle != nil {
		b.idle.Stop()
		b.idle = nil
	}
	// Set before the close ends, so an open that starts now waits.
	handshakes.closed(time.Now())
	safe.Go("control close", func() {
		if done != nil {
			defer close(done)
		}
		s.Close()
		log.Printf("[control] session closed after %s", age.Round(time.Second))
	})
}

// acquire returns a usable session, opening one when there is none.
func (b *controlBroker) acquire(ctx context.Context, camID string) (controlConn, error) {
	b.mu.Lock()
	for {
		if b.sess != nil && !b.retired {
			select {
			case <-b.sess.Done():
				b.retireLocked("session ended")
				continue
			default:
			}
			if b.now().Sub(b.openedAt) >= ctlMaxAge {
				b.retireLocked("max age")
				continue
			}
			b.users++
			if b.idle != nil {
				b.idle.Stop()
				b.idle = nil
			}
			s := b.sess
			b.mu.Unlock()
			return s, nil
		}
		var wait chan struct{}
		switch {
		case b.opening != nil:
			wait = b.opening
		case b.sess != nil:
			wait = b.closing
		}
		if wait != nil {
			b.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-wait:
			}
			b.mu.Lock()
			continue
		}

		done := make(chan struct{})
		b.opening = done
		b.mu.Unlock()
		// A panic in open must still clear b.opening, or every later
		// request waits on it.
		var s controlConn
		err := errControlOpenPanic
		safe.Call("control open", func() {
			s, err = b.open(ctx, camID)
			if errors.Is(err, gwell.ErrNoDeviceList) && ctx.Err() == nil {
				// The handshake came too soon after another one. open
				// waits for the spacing again.
				log.Printf("[control] no device list, trying the handshake again")
				s, err = b.open(ctx, camID)
			}
		})
		b.mu.Lock()
		b.opening = nil
		close(done)
		if err != nil {
			b.mu.Unlock()
			return nil, fmt.Errorf("open control session: %w", err)
		}
		b.sess, b.openedAt, b.retired = s, b.now(), false
	}
}

// release ends one request's use of s. superseded retires s.
func (b *controlBroker) release(s controlConn, superseded bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s != b.sess {
		return
	}
	b.users--
	if superseded {
		b.retireLocked("no ACK")
	}
	if b.users > 0 || b.sess == nil {
		return
	}
	if b.retired {
		b.closeLocked()
		return
	}
	if b.idle != nil {
		b.idle.Stop()
	}
	b.idle = time.AfterFunc(ctlIdle, func() {
		defer safe.Recover("control idle")
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.sess == s && b.users == 0 {
			b.closeLocked()
		}
	})
}

// shutdown closes the session and waits for the close.
func (b *controlBroker) shutdown() {
	b.mu.Lock()
	s := b.sess
	b.sess = nil
	if b.idle != nil {
		b.idle.Stop()
	}
	b.mu.Unlock()
	if s != nil {
		s.Close()
	}
}

func (b *controlBroker) camLock(camID string) *sync.Mutex {
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.camMu[camID]
	if m == nil {
		m = &sync.Mutex{}
		b.camMu[camID] = m
	}
	return m
}

// do runs fn for camID on a session. When the session turns out to be
// superseded, fn runs once more on a new session. fn must be safe to
// run twice: a write sets an absolute value, and a second reset does no harm.
func (b *controlBroker) do(ctx context.Context, camID string, fn func(s controlConn, tid uint64) error) error {
	m := b.camLock(camID)
	m.Lock()
	defer m.Unlock()
	for attempt := 0; ; attempt++ {
		s, err := b.acquire(ctx, camID)
		if err != nil {
			return err
		}
		tid, err := s.Device(camID)
		if err == nil {
			err = fn(s, tid)
		}
		superseded := errors.Is(err, gwell.ErrNoAck) || errors.Is(err, gwell.ErrControlClosed)
		b.release(s, superseded)
		if !superseded || attempt > 0 || ctx.Err() != nil {
			return err
		}
		log.Printf("[%s] control session superseded, trying a new one", camID)
	}
}

func readWithin(ctx context.Context, s controlConn, tid uint64, d time.Duration) ([]byte, error) {
	rctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return s.ReadProWritable(rctx, tid)
}

// ProWritable reads the camera's writable settings document.
func (b *controlBroker) ProWritable(ctx context.Context, camID string) ([]byte, error) {
	var js []byte
	err := b.do(ctx, camID, func(s controlConn, tid uint64) error {
		var err error
		js, err = readWithin(ctx, s, tid, ctlReadWait)
		return err
	})
	return js, err
}

// NightView reads the camera's nightViewMode.
func (b *controlBroker) NightView(ctx context.Context, camID string) (int, error) {
	js, err := b.ProWritable(ctx, camID)
	if err != nil {
		return 0, err
	}
	return gwell.NightViewMode.Read(js)
}

// ResetPosition starts the position reset of a pan camera. It returns when
// the camera has taken the command, before the motor is done.
func (b *controlBroker) ResetPosition(ctx context.Context, camID string) error {
	return b.do(ctx, camID, func(s controlConn, tid uint64) error {
		wctx, cancel := context.WithTimeout(ctx, ctlWriteWait)
		defer cancel()
		return s.ResetPosition(wctx, tid)
	})
}

// setResult is the outcome of Set.
type setResult struct {
	Before int `json:"before"`
	Target int `json:"target"`
	Value  int `json:"value"`
}

// Set writes the value that next makes from the camera's current one, and
// waits until a read shows it. The camera shows a new value about 10 s after
// the write. A camera without the setting gets no write.
func (b *controlBroker) Set(ctx context.Context, camID string, setting gwell.Setting, next func(before int) int) (setResult, error) {
	var res setResult
	err := b.do(ctx, camID, func(s controlConn, tid uint64) error {
		js, err := readWithin(ctx, s, tid, ctlReadWait)
		if err != nil {
			return err
		}
		if res.Before, err = setting.Read(js); err != nil {
			return err
		}
		res.Target = next(res.Before)
		res.Value = res.Before
		if res.Target == res.Before {
			return nil
		}
		wctx, cancel := context.WithTimeout(ctx, ctlWriteWait)
		err = s.Write(wctx, tid, setting, res.Target)
		cancel()
		if err != nil {
			return err
		}
		log.Printf("[%s] %s %#04x written, was %#04x", camID, setting, res.Target, res.Before)
		end := b.now().Add(ctlConfirmWindow)
		for b.now().Before(end) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(ctlConfirmDelay):
			}
			js, err := readWithin(ctx, s, tid, ctlConfirmReadMax)
			if errors.Is(err, gwell.ErrNoAck) || errors.Is(err, gwell.ErrControlClosed) {
				return err
			}
			if err != nil {
				continue
			}
			if v, err := setting.Read(js); err == nil {
				res.Value = v
				if v == res.Target {
					return nil
				}
			}
		}
		return errUnconfirmed
	})
	return res, err
}
