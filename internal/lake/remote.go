package lake

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// The actions the Wyze app sends to a pan camera (ha-wyzeapi#1041).
const (
	actionMove   = "camera-position::move-position"
	actionStop   = "camera-position::stop-move-position"
	actionGoTo   = "camera-position::set-position"
	actionReset  = "camera-position::reset-position"
	moveStep     = 1000 // the app's value
	stepPerDeg   = 30 * time.Millisecond
	maxStepSleep = 90 * stepPerDeg
)

// ErrNoPosition is a command that needs the camera's position in degrees. A
// Lake camera does not report one.
var ErrNoPosition = errors.New("this camera does not report its position")

// Actor sends a command to a camera. *Session has it.
type Actor interface {
	Action(action string, params any) error
	SetProperty(name string, value any) error
}

// Remote turns Lake cameras through their live sessions. A camera with no
// viewer has no session, and each command returns wyzectl.ErrCameraOffline.
type Remote struct {
	waypoints wyzeapi.WaypointSource

	mu       sync.Mutex
	sessions map[string]*attached
}

type attached struct{ actor Actor }

// NewRemote makes a Remote with no sessions.
func NewRemote(waypoints wyzeapi.WaypointSource) *Remote {
	return &Remote{waypoints: waypoints, sessions: map[string]*attached{}}
}

// Attach makes a the session of cam until release runs. The newest session
// of a camera gets the commands.
func (r *Remote) Attach(cam string, a Actor) (release func()) {
	entry := &attached{a}
	r.mu.Lock()
	r.sessions[cam] = entry
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		if r.sessions[cam] == entry {
			delete(r.sessions, cam)
		}
		r.mu.Unlock()
	}
}

// live is the session of cam.
func (r *Remote) live(cam string) (Actor, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.sessions[cam]; entry != nil {
		return entry.actor, nil
	}
	return nil, wyzectl.ErrCameraOffline
}

func (r *Remote) do(cam, action string, params any) error {
	a, err := r.live(cam)
	if err != nil {
		return err
	}
	return a.Action(action, params)
}

// RotateByAction turns the camera until RotationStop. A Lake camera has one
// speed, so speed has no effect.
func (r *Remote) RotateByAction(_ context.Context, cam string, dir wyzectl.RotationDirection, _ uint8) error {
	var direction string
	switch dir {
	case wyzectl.RotationStop:
		return r.do(cam, actionStop, object{})
	case wyzectl.RotationLeft:
		direction = "left"
	case wyzectl.RotationRight:
		direction = "right"
	case wyzectl.RotationUp:
		direction = "up"
	case wyzectl.RotationDown:
		direction = "down"
	default:
		return fmt.Errorf("lake: unknown direction %d", dir)
	}
	return r.do(cam, actionMove, object{"direction": direction, "step": moveStep})
}

// Step turns the camera for a short time, about deg degrees. It always
// sends the stop, also when ctx ends.
func (r *Remote) Step(ctx context.Context, cam string, dir wyzectl.RotationDirection, deg int) error {
	if err := r.RotateByAction(ctx, cam, dir, 0); err != nil {
		return err
	}
	wait := time.NewTimer(min(time.Duration(deg)*stepPerDeg, maxStepSleep))
	defer wait.Stop()
	select {
	case <-wait.C:
	case <-ctx.Done():
	}
	return r.do(cam, actionStop, object{})
}

// SetSiren starts or stops the siren.
func (r *Remote) SetSiren(_ context.Context, cam string, on bool) error {
	if on {
		return r.do(cam, "siren::siren-on", object{})
	}
	return r.do(cam, "siren::siren-off", object{})
}

// SetLight switches the light through property, CameraInfo.LakeLight.
func (r *Remote) SetLight(_ context.Context, cam, property string, on bool) error {
	a, err := r.live(cam)
	if err != nil {
		return err
	}
	return a.SetProperty(property, on)
}

// GoToPoint moves cam to waypoint n of the Wyze app, from 1.
func (r *Remote) GoToPoint(_ context.Context, cam string, info wyzeapi.CameraInfo, n int) error {
	if _, err := r.live(cam); err != nil {
		return err
	}
	p, err := r.waypoints.Point(info, n)
	if err != nil {
		return err
	}
	return r.goTo(cam, p)
}

// Home moves cam to its home waypoint. A camera with none resets its
// position, which turns it to the end stops first.
func (r *Remote) Home(_ context.Context, cam string, info wyzeapi.CameraInfo) error {
	if _, err := r.live(cam); err != nil {
		return err
	}
	n, p, err := r.waypoints.Home(info)
	if err != nil {
		return err
	}
	if n == 0 {
		return r.do(cam, actionReset, object{})
	}
	return r.goTo(cam, p)
}

func (r *Remote) goTo(cam string, p wyzeapi.Waypoint) error {
	return r.do(cam, actionGoTo, object{"horizontal": p.Horizontal, "vertical": p.Vertical})
}
