package main

import (
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
)

func TestHandshakeClock(t *testing.T) {
	var c handshakeClock
	start := time.Now()
	c.started(start)
	c.closed(start.Add(handshakeGap - time.Second))
	if got := c.videoReadyAt().Sub(start); got != handshakeGap {
		t.Errorf("video ready after %s, want %s", got, handshakeGap)
	}
	if got, want := c.controlReadyAt().Sub(start), handshakeGap-time.Second+ctlCloseGap; got != want {
		t.Errorf("control ready after %s, want %s", got, want)
	}
}

func TestLockHandshakeWaits(t *testing.T) {
	ready := time.Now().Add(30 * time.Millisecond)
	if !lockHandshake("cam", func() time.Time { return ready }, nil) {
		t.Fatal("no lock")
	}
	defer connectMu.Unlock()
	if time.Now().Before(ready) {
		t.Error("got the lock before the spacing ended")
	}
}

// A handshake that starts during the wait makes the next camera wait
// again.
func TestLockHandshakeWaitsAgain(t *testing.T) {
	first := time.Now().Add(-time.Second)
	second := time.Now().Add(30 * time.Millisecond)
	calls := 0
	readyAt := func() time.Time {
		calls++
		if calls == 1 {
			return first
		}
		return second
	}
	if !lockHandshake("cam", readyAt, nil) {
		t.Fatal("no lock")
	}
	defer connectMu.Unlock()
	if time.Now().Before(second) {
		t.Error("got the lock before the second spacing ended")
	}
}

func TestLockHandshakeStops(t *testing.T) {
	done := make(chan struct{})
	close(done)
	if lockHandshake("cam", func() time.Time { return time.Now().Add(time.Hour) }, done) {
		t.Fatal("got the lock after done")
	}
	if !connectMu.TryLock() {
		t.Fatal("the lock is still held")
	}
	connectMu.Unlock()
}

// The second camera uses the login of the first one and does not wait. A
// handshake comes again after the spacing.
func TestLockVideoSharesTheLogin(t *testing.T) {
	handshakes.started(time.Time{})
	t.Cleanup(func() { handshakes.started(time.Time{}) })

	lock := func() *gwell.Login {
		t.Helper()
		l, ok := lockVideo("cam", nil)
		if !ok {
			t.Fatal("no lock")
		}
		connectMu.Unlock()
		return l
	}
	if lock() != nil {
		t.Fatal("a login before the first handshake")
	}
	login := &gwell.Login{}
	handshakes.loggedIn(login)
	start := time.Now()
	if lock() != login {
		t.Error("the second camera does not use the login")
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("the second camera waited %s", took)
	}

	if l := handshakes.share(start.Add(handshakeGap)); l != nil {
		t.Error("the login is used after the spacing")
	}
	handshakes.started(time.Now().Add(-handshakeGap))
	if lock() != nil {
		t.Error("a new handshake keeps the old login")
	}
}

// With no login, as after a control handshake, a camera waits.
func TestLockVideoStops(t *testing.T) {
	handshakes.started(time.Now())
	t.Cleanup(func() { handshakes.started(time.Time{}) })
	done := make(chan struct{})
	close(done)
	if _, ok := lockVideo("cam", done); ok {
		t.Fatal("got the lock after done")
	}
	if !connectMu.TryLock() {
		t.Fatal("the lock is still held")
	}
	connectMu.Unlock()
}
