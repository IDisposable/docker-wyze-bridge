package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// Pan and tilt goes over the camera's video session as user data, so it
// needs a camera that streams.
//
//	POST /control/{cam}/ptz  {"direction":"left"}
//	    move until {"direction":"stop"}, for ptzMaxHold at the most
//	POST /control/{cam}/ptz  {"direction":"left","step":3}
//	    one step: 1 to 5 to the left or right, 1 to 3 up or down
//	POST /control/{cam}/ptz  {"point":2,"x":1200,"y":300}
//	    go to a waypoint: its number from 1 and its position
//	    200 {}; 409 when the camera does not stream

// Variables so tests can shorten them.
var (
	ptzRepeat  = 200 * time.Millisecond // a held move is sent again this often
	ptzMaxHold = 30 * time.Second
)

var ptzStop = []byte(`{"cmd":8,"stop":1}`)

type ptzMove struct {
	angle   string
	maxStep int
}

var ptzMoves = map[string]ptzMove{
	"right": {"0.0", 5},
	"down":  {"90.0", 3},
	"left":  {"180.0", 5},
	"up":    {"270.0", 3},
}

func (m ptzMove) step(n int) []byte {
	return fmt.Appendf(nil, `{"cmd":8,"angle":%s,"once":1,"slide_degree":%d}`, m.angle, n)
}

func (m ptzMove) held() []byte {
	return fmt.Appendf(nil, `{"cmd":8,"angle":%s}`, m.angle)
}

// ptzSender is the part of gwell.Session the control uses.
type ptzSender interface {
	SendUserData(msg []byte) error
}

// ptzControl sends moves to the cameras that stream.
type ptzControl struct {
	mu    sync.Mutex
	live  map[string]ptzSender
	holds map[string]int // the number of the held move of a camera
	last  int
}

func newPTZControl() *ptzControl {
	return &ptzControl{live: map[string]ptzSender{}, holds: map[string]int{}}
}

// livePTZ has the session of each camera that streams.
var livePTZ = newPTZControl()

func (c *ptzControl) attach(id string, s ptzSender) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.live[id] = s
	delete(c.holds, id)
}

func (c *ptzControl) detach(id string, s ptzSender) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.live[id] == s {
		delete(c.live, id)
		delete(c.holds, id)
	}
}

// sendLocked sends msgs in order to a camera that streams.
func (c *ptzControl) sendLocked(id string, msgs ...[]byte) error {
	s := c.live[id]
	if s == nil {
		return gwell.ErrNotStreaming
	}
	for _, msg := range msgs {
		if err := s.SendUserData(msg); err != nil {
			return err
		}
	}
	return nil
}

// stop ends a held move.
func (c *ptzControl) stop(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.holds, id)
	return c.sendLocked(id, ptzStop)
}

// once sends a command that ends by itself. It ends a held move first.
func (c *ptzControl) once(id string, msg []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, held := c.holds[id]; held {
		delete(c.holds, id)
		return c.sendLocked(id, ptzStop, msg)
	}
	return c.sendLocked(id, msg)
}

func ptzGoTo(point, x, y int) []byte {
	return fmt.Appendf(nil, `{"cmd":9,"op":"move","idx":%d,"x":%d,"y":%d}`, point, x, y)
}

// hold moves the camera until stop, another move, or ptzMaxHold.
func (c *ptzControl) hold(id string, m ptzMove) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.holds, id)
	if err := c.sendLocked(id, m.step(1)); err != nil {
		return err
	}
	c.last++
	hold := c.last
	c.holds[id] = hold
	tick, end := time.NewTicker(ptzRepeat), time.Now().Add(ptzMaxHold)
	safe.Go(safe.Name{id, "ptz hold"}, func() {
		defer tick.Stop()
		for now := range tick.C {
			if !c.again(id, hold, m, now.After(end)) {
				return
			}
		}
	})
	return nil
}

// again sends a held move once more, or its stop when it is over. It
// returns false when the hold has ended.
func (c *ptzControl) again(id string, hold int, m ptzMove, over bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.holds[id] != hold {
		return false
	}
	msg := m.held()
	if over {
		log.Printf("[%s] ptz: no stop after %s, stopping the move", id, ptzMaxHold)
		delete(c.holds, id)
		msg = ptzStop
	}
	if err := c.sendLocked(id, msg); err != nil {
		delete(c.holds, id)
		return false
	}
	return !over
}

func (p *proxy) postPTZ(w http.ResponseWriter, r *http.Request) {
	id, ok := controlCam(w, r)
	if !ok {
		return
	}
	var req struct {
		Direction string `json:"direction"`
		Step      int    `json:"step"`
		Point     int    `json:"point"`
		X         int    `json:"x"`
		Y         int    `json:"y"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad body")
		return
	}
	m, ok := ptzMoves[req.Direction]
	var err error
	switch {
	case req.Point > 0 && req.X >= 0 && req.Y >= 0 && req.Direction == "" && req.Step == 0:
		err = p.ptz.once(id, ptzGoTo(req.Point, req.X, req.Y))
	case req.Point != 0:
		writeJSONError(w, http.StatusBadRequest, "point must be 1 or more, with x and y 0 or more and no direction")
		return
	case req.Direction == "stop" && req.Step == 0:
		err = p.ptz.stop(id)
	case !ok || req.Step < 0 || req.Step > m.maxStep:
		writeJSONError(w, http.StatusBadRequest, "direction must be left, right, up, down or stop; step 1 to 5, or 1 to 3 up and down")
		return
	case req.Step > 0:
		err = p.ptz.once(id, m.step(req.Step))
	default:
		err = p.ptz.hold(id, m)
	}
	writeSent(w, err)
}

// maxReplies is how many quick replies the doorbell with the most of them has.
const maxReplies = 5

// postReply makes a doorbell say a quick reply, over its video session.
func (p *proxy) postReply(w http.ResponseWriter, r *http.Request) {
	id, ok := controlCam(w, r)
	if !ok {
		return
	}
	req := struct {
		Index int `json:"index"`
	}{Index: -1}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil || req.Index < 0 || req.Index >= maxReplies {
		writeJSONError(w, http.StatusBadRequest, "index must be 0 to 4")
		return
	}
	writeSent(w, p.ptz.once(id, fmt.Appendf(nil, `{"cmd":5,"idx":%d}`, req.Index)))
}

// writeSent replies to a command that went over the video session.
func writeSent(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, gwell.ErrNotStreaming):
		writeJSONError(w, http.StatusConflict, err.Error())
	case err != nil:
		writeControlError(w, err)
	default:
		writeJSON(w, http.StatusOK, struct{}{})
	}
}
