package wyzectl

import (
	"context"
	"errors"
	"net/url"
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
	known                bool // the setting was read at least once
	at                   time.Time
}

// Inverter has the direction rule, the last known flip settings and the motor
// state of the cameras. All clients share one, so a flip or a move that one
// client sends counts for the others.
type Inverter struct {
	rule func(cam string) Invert

	mu     sync.Mutex
	cams   map[string]flipState
	motors map[string]*motorState
}

// NewInverter returns an Inverter with the direction rule of each camera.
func NewInverter(rule func(cam string) Invert) *Inverter {
	return &Inverter{rule: rule, cams: map[string]flipState{}, motors: map[string]*motorState{}}
}

func (f *Inverter) get(cam string) flipState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cams[cam]
}

func (f *Inverter) set(cam string, st flipState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cams[cam] = st
}

// expire makes the next move read the setting again.
func (f *Inverter) expire(cam string) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.cams[cam]
	st.at = time.Time{}
	f.cams[cam] = st
}

// SetInvert gives the direction rules. Call before Woken.
func (c *Client) SetInvert(inv *Inverter) { c.invert = inv }

// PTZSwap says which motor directions of cam are the other way round in its
// picture. When the flip setting cannot be read, the last known one counts,
// and with none the picture is not flipped.
func (c *Client) PTZSwap(ctx context.Context, cam string) Swap {
	if c.invert == nil {
		return Swap{}
	}
	switch c.invert.rule(cam) {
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
	st := c.invert.get(cam)
	if time.Since(st.at) < flipTTL {
		return st
	}
	// With no known setting, a client that dials the camera waits for the
	// dial: the move needs it too, and a guess can turn the wrong way.
	if st.known || c.wake == "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, flipReadTimeout)
		defer cancel()
	}
	params, err := c.GetParams(ctx, cam)
	if err != nil {
		c.log.Debug().Err(err).Str("cam", cam).Msg("cannot read the flip setting for pan/tilt")
		// A camera that was not there says nothing about its next answer.
		if st.known || !unreached(err) {
			st.at = time.Now().Add(flipRetry - flipTTL)
			c.invert.set(cam, st)
		}
		return st
	}
	// Params 6 and 7: 1 is normal, 2 is flipped.
	flipped := func(id string) bool {
		n, _ := params[id].(float64)
		return n == 2
	}
	st = flipState{horizontal: flipped("6"), vertical: flipped("7"), known: true, at: time.Now()}
	c.invert.set(cam, st)
	return st
}

// unreached says whether a read failed with no answer from the camera.
func unreached(err error) bool {
	var transport *url.Error
	return errors.Is(err, ErrCameraOffline) || errors.As(err, &transport)
}
