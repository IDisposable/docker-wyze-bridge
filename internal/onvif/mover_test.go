package onvif

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

func newTestMover() *mover { return &mover{cam: "pan", log: zerolog.Nop()} }

// A stop that comes while the move still waits ends the move before it
// starts.
func TestMoveBehindItsStopIsDropped(t *testing.T) {
	mv, ptz, ctx := newTestMover(), &fakePTZ{}, context.Background()
	mv.send.Lock() // a slow command is on its way to the camera
	moved, stopped := make(chan error), make(chan error)
	go func() { moved <- mv.start(ctx, ptz, wyzectl.RotationUp, 5, time.Minute) }()
	for mv.last.Load() != 1 {
		time.Sleep(time.Millisecond)
	}
	go func() { stopped <- mv.stop(ctx, ptz) }()
	for mv.last.Load() != 2 {
		time.Sleep(time.Millisecond)
	}
	mv.send.Unlock()
	if err := errors.Join(<-moved, <-stopped); err != nil {
		t.Fatal(err)
	}
	if got := ptz.all(); !slices.Equal(got, []string{"rotate pan 0 1"}) {
		t.Errorf("calls = %q, want only the stop", got)
	}
}

func TestStopIsSentAgain(t *testing.T) {
	stopRetryWait = time.Millisecond
	t.Cleanup(func() { stopRetryWait = 300 * time.Millisecond })
	mv, fails := newTestMover(), 2
	ptz := &fakePTZ{rotate: func(wyzectl.RotationDirection) error {
		if fails--; fails >= 0 {
			return errors.New("timeout")
		}
		return nil
	}}
	if err := mv.stop(context.Background(), ptz); err != nil {
		t.Fatal(err)
	}
	if n := len(ptz.all()); n != 3 {
		t.Errorf("%d stops sent, want 3", n)
	}

	// An offline camera has no motor to stop.
	offline := &fakePTZ{rotate: func(wyzectl.RotationDirection) error { return wyzectl.ErrCameraOffline }}
	if err := mv.stop(context.Background(), offline); !errors.Is(err, wyzectl.ErrCameraOffline) || len(offline.all()) != 1 {
		t.Errorf("offline: %v after %d stops", err, len(offline.all()))
	}
}

// The camera can take a move whose reply is late, so the stop goes out too.
func TestFailedMoveIsStopped(t *testing.T) {
	mv := newTestMover()
	ptz := &fakePTZ{rotate: func(dir wyzectl.RotationDirection) error {
		if dir != wyzectl.RotationStop {
			return errors.New("timeout")
		}
		return nil
	}}
	if err := mv.start(context.Background(), ptz, wyzectl.RotationUp, 5, 10*time.Millisecond); err == nil {
		t.Fatal("no error")
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(ptz.all()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := ptz.all(); !slices.Equal(got, []string{"rotate pan 3 5", "rotate pan 0 1"}) {
		t.Errorf("calls = %q", got)
	}
}

// The timeout of a move does not stop the move that came after it.
func TestOldTimeoutLeavesNewMove(t *testing.T) {
	mv, ptz, ctx := newTestMover(), &fakePTZ{}, context.Background()
	_ = mv.start(ctx, ptz, wyzectl.RotationUp, 5, 10*time.Millisecond)
	_ = mv.start(ctx, ptz, wyzectl.RotationLeft, 5, time.Minute)
	time.Sleep(100 * time.Millisecond)
	if got := ptz.last(); got != "rotate pan 1 5" {
		t.Errorf("last = %q", got)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s", what)
		}
	}
}

// A command that failed takes no move's place, so the move still stops.
func TestFailedCommandLeavesTheTimeoutStop(t *testing.T) {
	mv, ptz, ctx := newTestMover(), &fakePTZ{}, context.Background()
	_ = mv.start(ctx, ptz, wyzectl.RotationUp, 5, 50*time.Millisecond)
	if err := mv.do(ctx, func(context.Context) error { return errors.New("no position") }); err == nil {
		t.Fatal("no error")
	}
	waitFor(t, "stop", func() bool { return ptz.last() == "rotate pan 0 1" })

	_ = mv.start(ctx, ptz, wyzectl.RotationUp, 5, 20*time.Millisecond)
	_ = mv.do(ctx, func(context.Context) error { return nil })
	time.Sleep(80 * time.Millisecond)
	if got := ptz.last(); got != "rotate pan 3 5" {
		t.Errorf("last = %q, want no stop after a command that worked", got)
	}
}

// The timeout of the move sends the stop that the client could not.
func TestTimeoutAfterAFailedStop(t *testing.T) {
	stopRetryWait = time.Millisecond
	t.Cleanup(func() { stopRetryWait = 300 * time.Millisecond })
	fails := stopTries
	ptz := &fakePTZ{rotate: func(dir wyzectl.RotationDirection) error {
		if dir == wyzectl.RotationStop {
			if fails--; fails >= 0 {
				return errors.New("timeout")
			}
		}
		return nil
	}}
	mv, ctx := newTestMover(), context.Background()
	_ = mv.start(ctx, ptz, wyzectl.RotationUp, 5, 100*time.Millisecond)
	if err := mv.stop(ctx, ptz); err == nil {
		t.Fatal("the stop did not fail")
	}
	waitFor(t, "stop from the timeout", func() bool { return len(ptz.all()) == 1+stopTries+1 })
}

type ctxPTZ struct {
	fakePTZ
	err error
}

func (c *ctxPTZ) RotateByAction(ctx context.Context, _ string, _ wyzectl.RotationDirection, _ uint8) error {
	c.err = ctx.Err()
	return c.err
}

// The time a stop waits for an earlier command does not count for it.
func TestStopHasItsOwnTime(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	ptz := &ctxPTZ{}
	if err := newTestMover().stop(ctx, ptz); err != nil || ptz.err != nil {
		t.Errorf("stop: %v, context: %v", err, ptz.err)
	}
}

func TestSwapXY(t *testing.T) {
	x, y := swapXY(wyzectl.Swap{Horizontal: true}, 0.5, -1)
	if x != -0.5 || y != -1 {
		t.Errorf("got %v %v", x, y)
	}
	x, y = swapXY(wyzectl.Swap{Vertical: true}, 0.5, -1)
	if x != 0.5 || y != 1 {
		t.Errorf("got %v %v", x, y)
	}
}
