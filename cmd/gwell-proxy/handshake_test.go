package main

import (
	"testing"
	"time"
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
