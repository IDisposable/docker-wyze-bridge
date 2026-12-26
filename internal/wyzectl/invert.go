package wyzectl

import (
	"context"
	"sync"
	"time"
)

// Invert says when the motor directions of a pan camera are the other way
// round in its picture.
type Invert int

const (
	// InvertNever: the motor's left is left in the picture.
	InvertNever Invert = iota
	// InvertAlways: the motor's left is right in the picture, and its up is
	// down.
	InvertAlways
	// InvertFlipped: the directions of an axis are the other way round while
	// the picture is flipped on that axis.
	InvertFlipped
	// InvertUnflipped: the directions of an axis are the other way round
	// while the picture is not flipped on that axis. The motor directions of
	// the Pan v3 are the ones of a camera that hangs upside down.
	InvertUnflipped
)

// Swap has the axes whose motor directions are the other way round in the
// picture.
type Swap struct{ Horizontal, Vertical bool }

// Direction is the motor direction that moves the picture to dir.
func (s Swap) Direction(dir RotationDirection) RotationDirection {
	switch {
	case s.Horizontal && dir == RotationLeft:
		return RotationRight
	case s.Horizontal && dir == RotationRight:
		return RotationLeft
	case s.Vertical && dir == RotationUp:
		return RotationDown
	case s.Vertical && dir == RotationDown:
		return RotationUp
	}
	return dir
}

const (
	// flipTTL is how long a flip setting that was read stays in use. The
	// user can change it in the Wyze app at any time.
	flipTTL = time.Minute
	// flipReadTimeout bounds the read before the first move, and
	// flipRetry is the wait after a read that failed.
	flipReadTimeout = 3 * time.Second
	flipRetry       = 15 * time.Second
)

type flipState struct {
	horizontal, vertical bool
	at                   time.Time
}

// flips keeps the flip settings by camera. All copies of a Client share it.
type flips struct {
	mu   sync.Mutex
	cams map[string]flipState
}

func (f *flips) get(cam string) (flipState, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.cams[cam]
	return st, ok
}

func (f *flips) set(cam string, st flipState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cams[cam] = st
}

// expire makes the next move read the setting again.
func (f *flips) expire(cam string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.cams[cam]
	st.at = time.Time{}
	f.cams[cam] = st
}

// SetInvert gives the direction rule of each camera. Call before Woken.
func (c *Client) SetInvert(rule func(cam string) Invert) { c.invert = rule }

// PTZSwap says which motor directions of cam are the other way round in its
// picture. When the flip setting cannot be read, the last known one counts,
// and with none the picture is not flipped.
func (c *Client) PTZSwap(ctx context.Context, cam string) Swap {
	if c.invert == nil {
		return Swap{}
	}
	switch c.invert(cam) {
	case InvertAlways:
		return Swap{Horizontal: true, Vertical: true}
	case InvertFlipped:
		st := c.flipState(ctx, cam)
		return Swap{Horizontal: st.horizontal, Vertical: st.vertical}
	case InvertUnflipped:
		st := c.flipState(ctx, cam)
		return Swap{Horizontal: !st.horizontal, Vertical: !st.vertical}
	}
	return Swap{}
}

func (c *Client) flipState(ctx context.Context, cam string) flipState {
	st, ok := c.flips.get(cam)
	if ok && time.Since(st.at) < flipTTL {
		return st
	}
	ctx, cancel := context.WithTimeout(ctx, flipReadTimeout)
	defer cancel()
	params, err := c.GetParams(ctx, cam)
	if err != nil {
		c.log.Debug().Err(err).Str("cam", cam).Msg("cannot read the flip setting for pan/tilt")
		st.at = time.Now().Add(flipRetry - flipTTL)
		c.flips.set(cam, st)
		return st
	}
	// Params 6 and 7: 1 is normal, 2 is flipped.
	flipped := func(id string) bool {
		n, _ := params[id].(float64)
		return n == 2
	}
	st = flipState{horizontal: flipped("6"), vertical: flipped("7"), at: time.Now()}
	c.flips.set(cam, st)
	return st
}
