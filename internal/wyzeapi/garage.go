package wyzeapi

import (
	"errors"
	"fmt"
	"time"
)

// GarageMoveTime is longer than a door needs to move. In that time P1056 can
// have the old state, and a second trigger stops or turns the door.
const GarageMoveTime = 30 * time.Second

var (
	// ErrGarageMoving is a command less than GarageMoveTime after the last.
	ErrGarageMoving = errors.New("the garage door can still be moving; try again in 30 seconds")
	// ErrGarageUnknown is a door whose state Wyze does not report.
	ErrGarageUnknown = errors.New("the state of the garage door is not known, so the bridge does not move it")
)

// HasGarageDoor says whether MoveGarageDoor works for the camera.
func (c CameraInfo) HasGarageDoor() bool { return c.HasGarageDongle() && !c.UsesDeviceMgmt() }

// GarageDoorOpen reads P1056 of a camera with the garage door controller, as
// in wyzeapy: 1 is open, 2 is closed by an automation, 0 is closed by the
// app. ok is false for another value.
func GarageDoorOpen(p1056 string) (open, ok bool) {
	return p1056 == "1", p1056 == "0" || p1056 == "1" || p1056 == "2"
}

// MoveGarageDoor opens or closes the door. Wyze has one trigger that moves
// the door either way, so this reads the state first and sends nothing when
// the door is there already.
func (c *Client) MoveGarageDoor(cam CameraInfo, open bool) error {
	if !cam.HasGarageDoor() {
		return ErrNotSupported
	}
	c.garageMu.Lock()
	defer c.garageMu.Unlock()
	if time.Since(c.garageMoved[cam.MAC]) < GarageMoveTime {
		return ErrGarageMoving
	}
	props, err := c.GetPropertyList(cam)
	if err != nil {
		return fmt.Errorf("garage door state: %w", err)
	}
	isOpen, ok := GarageDoorOpen(props["P1056"])
	switch {
	case !ok:
		return ErrGarageUnknown
	case isOpen == open:
		return nil
	}
	// Before the reply: a request that times out can move the door too.
	if c.garageMoved == nil {
		c.garageMoved = map[string]time.Time{}
	}
	c.garageMoved[cam.MAC] = time.Now()
	return c.RunAction(cam, "garage_door_trigger")
}
