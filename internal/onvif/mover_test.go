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
