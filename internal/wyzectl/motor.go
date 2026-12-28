package wyzectl

import (
	"context"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// stopRepeats has the wait before each repeat of a stop. A rotate_action is
// one UDP packet with no reply: when a stop is lost, the motor turns until
// its limit.
var stopRepeats = []time.Duration{150 * time.Millisecond, 250 * time.Millisecond}

// repeatTimeout bounds one repeat, and so the wait of a newer command.
const repeatTimeout = time.Second

// motorState counts the motor commands of one camera.
type motorState struct {
	mu  sync.Mutex
	seq uint64
}

// next counts a new command. It waits for a repeat that is on its way.
func (m *motorState) next() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	return m.seq
}

// motor is the state of cam's motor, nil without an Inverter.
func (c *Client) motor(cam string) *motorState {
	if c.invert == nil {
		return nil
	}
	c.invert.mu.Lock()
	defer c.invert.mu.Unlock()
	m := c.invert.motors[cam]
	if m == nil {
		m = &motorState{}
		c.invert.motors[cam] = m
	}
	return m
}

// postMotor sends a command that moves or stops the motor. It ends the
// repeats of an older stop.
func (c *Client) postMotor(ctx context.Context, cam, command string, body any) error {
	if m := c.motor(cam); m != nil {
		m.next()
	}
	return c.postJSON(ctx, cam, command, body)
}

// postStop sends a stop, and sends it again after each wait of stopRepeats
// while no newer motor command came.
func (c *Client) postStop(ctx context.Context, cam, command string, body any) error {
	m := c.motor(cam)
	if m == nil {
		return c.postJSON(ctx, cam, command, body)
	}
	seq := m.next()
	if err := c.postJSON(ctx, cam, command, body); err != nil {
		return err
	}
	again := *c
	again.wake = "" // the session of the first stop is still open
	waits := stopRepeats
	safe.Go("ptz-stop-repeat", func() {
		for _, wait := range waits {
			time.Sleep(wait)
			if !again.repeat(m, seq, cam, command, body) {
				return
			}
		}
	})
	return nil
}

// repeat sends a command again when it is still the newest one. The lock
// keeps a newer command from arriving at the camera before the repeat.
func (c *Client) repeat(m *motorState, seq uint64, cam, command string, body any) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seq != seq {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), repeatTimeout)
	defer cancel()
	if err := c.postJSON(ctx, cam, command, body); err != nil {
		c.log.Debug().Err(err).Str("cam", cam).Msg("cannot repeat the pan/tilt stop")
		return false
	}
	return true
}
