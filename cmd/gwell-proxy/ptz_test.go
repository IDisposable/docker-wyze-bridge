package main

import (
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
)

type fakeSender struct {
	mu   sync.Mutex
	msgs []string
	err  error
}

func (f *fakeSender) SendUserData(msg []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.msgs = append(f.msgs, string(msg))
	return nil
}

func (f *fakeSender) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.msgs)
}

func fastPTZ(t *testing.T, repeat, hold time.Duration) {
	r, h := ptzRepeat, ptzMaxHold
	ptzRepeat, ptzMaxHold = repeat, hold
	t.Cleanup(func() { ptzRepeat, ptzMaxHold = r, h })
}

func postPTZ(p *proxy, body string) int {
	w := httptest.NewRecorder()
	p.routes().ServeHTTP(w, httptest.NewRequest("POST", "/control/cam1/ptz", strings.NewReader(body)))
	return w.Code
}

func newPTZProxy() *proxy {
	return &proxy{ctl: newControlBroker(nil), ptz: newPTZControl(), hubs: map[string]*hub{}}
}

func TestPTZHTTP(t *testing.T) {
	p, s := newPTZProxy(), &fakeSender{}
	if code := postPTZ(p, `{"direction":"left","step":1}`); code != 409 {
		t.Fatalf("no stream: %d", code)
	}
	p.ptz.attach("CAM1", s)
	for body, want := range map[string]int{
		`{"direction":"left","step":5}`: 200,
		`{"direction":"left","step":6}`: 400,
		`{"direction":"up","step":4}`:   400,
		`{"direction":"up","step":-1}`:  400,
		`{"direction":"away"}`:          400,
		`{"direction":"stop","step":1}`: 400,
		`{"step":1}`:                    400,
		`{"point":-1,"x":1,"y":1}`:      400,
		`{"point":1,"x":-1,"y":1}`:      400,
		`{"point":1,"direction":"up"}`:  400,
		`x`:                             400,
	} {
		if code := postPTZ(p, body); code != want {
			t.Errorf("%s: %d, want %d", body, code, want)
		}
	}
	if got := s.sent(); len(got) != 1 || got[0] != `{"cmd":8,"angle":180.0,"once":1,"slide_degree":5}` {
		t.Errorf("sent %v", got)
	}
	s.err = gwell.ErrNotStreaming
	if code := postPTZ(p, `{"direction":"left"}`); code != 409 {
		t.Errorf("closed session: %d", code)
	}
}

func TestReplyHTTP(t *testing.T) {
	p, s := newPTZProxy(), &fakeSender{}
	post := func(body string) int {
		w := httptest.NewRecorder()
		p.routes().ServeHTTP(w, httptest.NewRequest("POST", "/control/cam1/reply", strings.NewReader(body)))
		return w.Code
	}
	if code := post(`{"index":0}`); code != 409 {
		t.Fatalf("no stream: %d", code)
	}
	p.ptz.attach("CAM1", s)
	for body, want := range map[string]int{`{"index":4}`: 200, `{"index":5}`: 400, `{"index":-1}`: 400, `{}`: 400, `x`: 400} {
		if code := post(body); code != want {
			t.Errorf("%s: %d, want %d", body, code, want)
		}
	}
	if got := s.sent(); !slices.Equal(got, []string{`{"cmd":5,"idx":4}`}) {
		t.Errorf("sent %v", got)
	}
}

func TestPTZGoToEndsHold(t *testing.T) {
	fastPTZ(t, time.Minute, time.Minute)
	p, s := newPTZProxy(), &fakeSender{}
	p.ptz.attach("CAM1", s)
	for _, body := range []string{`{"direction":"left"}`, `{"point":2,"x":1200,"y":0}`} {
		if code := postPTZ(p, body); code != 200 {
			t.Fatalf("%s: %d", body, code)
		}
	}
	want := []string{string(ptzStop), `{"cmd":9,"op":"move","idx":2,"x":1200,"y":0}`}
	if got := s.sent(); len(got) != 3 || !slices.Equal(got[1:], want) {
		t.Errorf("sent %v, want a move, then %v", got, want)
	}
}

func TestPTZHoldUntilStop(t *testing.T) {
	fastPTZ(t, 5*time.Millisecond, time.Minute)
	p, s := newPTZProxy(), &fakeSender{}
	p.ptz.attach("CAM1", s)
	if code := postPTZ(p, `{"direction":"up"}`); code != 200 {
		t.Fatal(code)
	}
	waitFor(t, "repeats", func() bool { return len(s.sent()) >= 3 })
	if code := postPTZ(p, `{"direction":"stop"}`); code != 200 {
		t.Fatal(code)
	}
	time.Sleep(30 * time.Millisecond)
	got := s.sent()
	if got[0] != `{"cmd":8,"angle":270.0,"once":1,"slide_degree":1}` || got[1] != `{"cmd":8,"angle":270.0}` {
		t.Errorf("start of the move: %v", got[:2])
	}
	if i := slices.Index(got, string(ptzStop)); i != len(got)-1 {
		t.Errorf("the stop is message %d of %d", i+1, len(got))
	}
}

func TestPTZHoldEndsAlone(t *testing.T) {
	fastPTZ(t, 5*time.Millisecond, 20*time.Millisecond)
	c, s := newPTZControl(), &fakeSender{}
	c.attach("CAM1", s)
	if err := c.hold("CAM1", ptzMoves["down"]); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "stop", func() bool { return slices.Contains(s.sent(), string(ptzStop)) })
	n := len(s.sent())
	time.Sleep(30 * time.Millisecond)
	if len(s.sent()) != n || len(c.holds) != 0 {
		t.Error("the move continues after its stop")
	}
}

func TestPTZNewMoveReplacesHold(t *testing.T) {
	fastPTZ(t, 5*time.Millisecond, time.Minute)
	c, s := newPTZControl(), &fakeSender{}
	c.attach("CAM1", s)
	_ = c.hold("CAM1", ptzMoves["left"])
	_ = c.hold("CAM1", ptzMoves["right"])
	at := len(s.sent())
	time.Sleep(30 * time.Millisecond)
	for _, m := range s.sent()[at:] {
		if !strings.Contains(m, `"angle":0.0`) {
			t.Errorf("sent %s after the new move", m)
		}
	}
	if err := c.once("CAM1", ptzMoves["up"].step(2)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	got := s.sent()
	want := []string{string(ptzStop), `{"cmd":8,"angle":270.0,"once":1,"slide_degree":2}`}
	if !slices.Equal(got[len(got)-2:], want) {
		t.Errorf("end %v, want %v", got[len(got)-2:], want)
	}
}

func TestPTZDetach(t *testing.T) {
	fastPTZ(t, 5*time.Millisecond, time.Minute)
	c, old, s := newPTZControl(), &fakeSender{}, &fakeSender{}
	c.attach("CAM1", old)
	c.attach("CAM1", s)
	c.detach("CAM1", old)
	if err := c.hold("CAM1", ptzMoves["left"]); err != nil {
		t.Fatalf("an old session took the new one away: %v", err)
	}
	c.detach("CAM1", s)
	n := len(s.sent())
	time.Sleep(30 * time.Millisecond)
	if len(s.sent()) != n {
		t.Error("the move continues after the session")
	}
	if err := c.stop("CAM1"); err == nil {
		t.Error("stop without a session gave no error")
	}
}
