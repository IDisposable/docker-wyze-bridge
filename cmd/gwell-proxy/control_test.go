package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// fakeConn is one control session. The camera shows a written value
// after lag reads.
type fakeConn struct {
	mu       sync.Mutex
	value    int
	pending  int
	lag      int
	writes   []int
	resets   int
	noAck    bool
	done     chan struct{}
	closed   atomic.Bool
	readHook func()
}

func newFakeConn(value, lag int) *fakeConn {
	return &fakeConn{value: value, pending: -1, lag: lag, done: make(chan struct{})}
}

func (c *fakeConn) Device(name string) (uint64, error) {
	if name == "MISSING" {
		return 0, gwell.ErrNoDevice
	}
	return 1, nil
}

func (c *fakeConn) ReadProWritable(ctx context.Context, tid uint64) ([]byte, error) {
	if c.readHook != nil {
		c.readHook()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed.Load() {
		return nil, gwell.ErrControlClosed
	}
	if c.noAck {
		return nil, gwell.ErrNoAck
	}
	if c.pending >= 0 {
		if c.lag == 0 {
			c.value, c.pending = c.pending, -1
		} else {
			c.lag--
		}
	}
	return fmt.Appendf(nil, `{"ProWritable":{"videoSetting":{"setVal":{"nightViewMode":%d}},"light":{"setVal":{"iRLight":0}}}}`, c.value), nil
}

func (c *fakeConn) Write(ctx context.Context, tid uint64, s gwell.Setting, v int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.noAck {
		return gwell.ErrNoAck
	}
	c.writes = append(c.writes, v)
	c.pending = v
	return nil
}

func (c *fakeConn) ResetPosition(context.Context, uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.noAck {
		return gwell.ErrNoAck
	}
	c.resets++
	return nil
}

func (c *fakeConn) Done() <-chan struct{} { return c.done }

func (c *fakeConn) Close() {
	if c.closed.CompareAndSwap(false, true) {
		close(c.done)
	}
}

// fakeOpener hands out the sessions in conns, one per open.
type fakeOpener struct {
	mu    sync.Mutex
	conns []*fakeConn
	opens int
	delay time.Duration
	errs  []error // returned first, one per open
}

func (o *fakeOpener) open(ctx context.Context, camID string) (controlConn, error) {
	time.Sleep(o.delay)
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.errs) > 0 {
		err := o.errs[0]
		o.errs = o.errs[1:]
		return nil, err
	}
	if o.opens >= len(o.conns) {
		return nil, errors.New("no more sessions")
	}
	c := o.conns[o.opens]
	o.opens++
	return c, nil
}

func allLenses(lenses, mode int) func(int) int {
	return func(v int) int { return gwell.NightViewMode.With(v, lenses, mode) }
}

func fastControl(t *testing.T) {
	t.Helper()
	idle, delay, window := ctlIdle, ctlConfirmDelay, ctlConfirmWindow
	ctlIdle, ctlConfirmDelay, ctlConfirmWindow = 100*time.Millisecond, 10*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() { ctlIdle, ctlConfirmDelay, ctlConfirmWindow = idle, delay, window })
}

func TestBrokerSetConfirms(t *testing.T) {
	fastControl(t)
	c := newFakeConn(0x0000, 3)
	b := newControlBroker((&fakeOpener{conns: []*fakeConn{c}}).open)
	res, err := b.Set(context.Background(), "CAM", gwell.NightViewMode, allLenses(2, 2))
	if err != nil {
		t.Fatal(err)
	}
	if res.Before != 0 || res.Target != 0x0202 || res.Value != 0x0202 {
		t.Fatalf("%+v", res)
	}
	if len(c.writes) != 1 {
		t.Fatalf("writes %v", c.writes)
	}

	// The same value again sends no write.
	if _, err := b.Set(context.Background(), "CAM", gwell.NightViewMode, allLenses(2, 2)); err != nil || len(c.writes) != 1 {
		t.Fatalf("second set: %v, writes %v", err, c.writes)
	}
}

func TestBrokerSetOneLensKeepsOther(t *testing.T) {
	fastControl(t)
	c := newFakeConn(0x0200, 0)
	b := newControlBroker((&fakeOpener{conns: []*fakeConn{c}}).open)
	res, err := b.Set(context.Background(), "CAM", gwell.NightViewMode, allLenses(1, 1))
	if err != nil || res.Target != 0x0201 {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestBrokerSetUnconfirmed(t *testing.T) {
	fastControl(t)
	c := newFakeConn(0, 1000)
	b := newControlBroker((&fakeOpener{conns: []*fakeConn{c}}).open)
	res, err := b.Set(context.Background(), "CAM", gwell.NightViewMode, allLenses(1, 2))
	if !errors.Is(err, errUnconfirmed) || res.Value != 0 || res.Target != 2 {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestBrokerSupersededRetriesOnNewSession(t *testing.T) {
	fastControl(t)
	old := newFakeConn(0, 0)
	old.noAck = true
	fresh := newFakeConn(0x0101, 0)
	o := &fakeOpener{conns: []*fakeConn{old, fresh}}
	b := newControlBroker(o.open)
	v, err := b.NightView(context.Background(), "CAM")
	if err != nil || v != 0x0101 {
		t.Fatalf("%#x, %v", v, err)
	}
	if o.opens != 2 {
		t.Fatalf("opens %d", o.opens)
	}
	waitClosed(t, old)
}

func TestBrokerSharesSessionAndClosesWhenIdle(t *testing.T) {
	fastControl(t)
	c := newFakeConn(0, 0)
	o := &fakeOpener{conns: []*fakeConn{c}, delay: 20 * time.Millisecond}
	b := newControlBroker(o.open)
	var wg sync.WaitGroup
	for _, cam := range []string{"A", "B", "C"} {
		wg.Go(func() {
			if _, err := b.NightView(context.Background(), cam); err != nil {
				t.Errorf("%s: %v", cam, err)
			}
		})
	}
	wg.Wait()
	if o.opens != 1 {
		t.Fatalf("opens %d", o.opens)
	}
	waitClosed(t, c)
}

func TestBrokerVideoRetiresSession(t *testing.T) {
	fastControl(t)
	first := newFakeConn(0, 0)
	second := newFakeConn(0, 0)
	o := &fakeOpener{conns: []*fakeConn{first, second}}
	b := newControlBroker(o.open)

	// A video handshake during a read: the session closes after the
	// read, and the next request opens a new one.
	first.readHook = func() {
		first.readHook = nil
		b.videoStarting()
		if first.closed.Load() {
			t.Error("closed under a running request")
		}
	}
	if _, err := b.NightView(context.Background(), "CAM"); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, first)
	if _, err := b.NightView(context.Background(), "CAM"); err != nil {
		t.Fatal(err)
	}
	if o.opens != 2 {
		t.Fatalf("opens %d", o.opens)
	}
}

func TestBrokerOpenFails(t *testing.T) {
	b := newControlBroker((&fakeOpener{}).open)
	if _, err := b.NightView(context.Background(), "CAM"); err == nil {
		t.Fatal("no error")
	}
}

func TestBrokerRetriesNoDeviceList(t *testing.T) {
	noList := fmt.Errorf("gwell control: %w", gwell.ErrNoDeviceList)
	for name, tc := range map[string]struct {
		errs []error
		ok   bool
	}{
		"one":         {[]error{noList}, true},
		"two":         {[]error{noList, noList}, false},
		"other error": {[]error{errors.New("get token")}, false},
	} {
		o := &fakeOpener{conns: []*fakeConn{newFakeConn(1, 0)}, errs: tc.errs}
		b := newControlBroker(o.open)
		if _, err := b.NightView(context.Background(), "CAM"); (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok %v", name, err, tc.ok)
		}
		b.shutdown()
	}
}

func waitClosed(t *testing.T, c *fakeConn) {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		t.Fatal("session not closed")
	}
}

// A settings read waits for the first frame of a stream that starts.
func TestSettingsWaitForVideo(t *testing.T) {
	fastControl(t)
	grace, wait := videoGrace, videoWait
	videoGrace, videoWait = 20*time.Millisecond, 5*time.Second
	t.Cleanup(func() { videoGrace, videoWait = grace, wait })

	o := &fakeOpener{conns: []*fakeConn{newFakeConn(2, 0)}}
	h := newHub("SETTLE", nil, time.Second, 20)
	h.stats.setActive(time.Now())
	t.Cleanup(func() { h.stats.setActive(time.Time{}) })
	p := &proxy{ctl: newControlBroker(o.open), hubs: map[string]*hub{"SETTLE": h}}

	reply := make(chan string, 1)
	go safe.Call("settings", func() {
		w := httptest.NewRecorder()
		p.routes().ServeHTTP(w, httptest.NewRequest("GET", "/control/cam1/settings", nil))
		reply <- w.Body.String()
	})
	select {
	case body := <-reply:
		t.Fatalf("read before the video: %s", body)
	case <-time.After(150 * time.Millisecond):
	}
	h.stats.add(1)
	select {
	case body := <-reply:
		if strings.TrimSpace(body) != `{"irled":0,"night_vision":2}` {
			t.Fatalf("settings %s", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no reply after the first frame")
	}

	// A camera that never sends a frame does not block the read for good.
	videoWait = 50 * time.Millisecond
	h.stats.setActive(time.Now().Add(time.Hour))
	if !p.waitVideo(context.Background()) {
		t.Fatal("no end to the wait")
	}
}

func TestControlHTTP(t *testing.T) {
	fastControl(t)
	c := newFakeConn(0x0102, 0)
	p := &proxy{ctl: newControlBroker((&fakeOpener{conns: []*fakeConn{c}}).open), hubs: map[string]*hub{}}
	srv := httptest.NewServer(p.routes())
	defer srv.Close()

	do := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(data)
	}

	if code, body := do("GET", "/control/cam1/nightvision?lenses=2", ""); code != 200 || !strings.Contains(body, `"modes":["on","off"]`) {
		t.Fatalf("get: %d %s", code, body)
	}
	if code, _ := do("GET", "/control/cam1/nightvision?lenses=3", ""); code != 400 {
		t.Fatalf("lenses=3: %d", code)
	}
	if code, _ := do("PUT", "/control/cam1/nightvision", `{"mode":"bright"}`); code != 400 {
		t.Fatalf("bad mode: %d", code)
	}
	if code, body := do("PUT", "/control/cam1/nightvision", `{"mode":"auto","lenses":2}`); code != 200 || !strings.Contains(body, `"value":0`) {
		t.Fatalf("put: %d %s", code, body)
	}
	// Lens 1 is auto and lens 2 off; only lens 2 changes, in one write.
	c.mu.Lock()
	c.value, c.pending = 0x0100, 0x0100
	c.mu.Unlock()
	if code, body := do("PUT", "/control/cam1/nightvision", `{"modes":["","on"]}`); code != 200 || !strings.Contains(body, `"before":256,"target":512,"value":512`) {
		t.Fatalf("lens 2 on: %d %s", code, body)
	}
	if code, body := do("PUT", "/control/cam1/nightvision", `{"modes":["on","off"]}`); code != 200 || !strings.Contains(body, `"target":258`) {
		t.Fatalf("a mode for each lens: %d %s", code, body)
	}
	for _, body := range []string{`{"modes":[]}`, `{"modes":["",""]}`, `{"modes":["on","dim"]}`, `{"modes":["on","on","on"]}`, `{"modes":["on"],"lenses":2}`} {
		if code, _ := do("PUT", "/control/cam1/nightvision", body); code != 400 {
			t.Errorf("%s: %d, want 400", body, code)
		}
	}
	if len(c.writes) != 3 {
		t.Fatalf("writes %v, want one for each set", c.writes)
	}
	c.writes = c.writes[:1]
	for _, tc := range []struct {
		name, body string
		code       int
	}{
		{"irled", `{"value":0,"lenses":2}`, 200},
		{"irled", `{"value":2}`, 400},
		{"irled", `{}`, 400},
		{"status_light", `{"value":1}`, 501}, // not in the document
		{"motion_sensitivity", `{"value":0}`, 400},
		{"motion_sensitivity", `{"value":101}`, 400},
		{"motion_sensitivity", `{"value":40}`, 501},
		{"motion_level", `{"value":5}`, 400},
		{"wdr", `{"value":1}`, 501},
		{"turnOff", `{"value":1}`, 404},
	} {
		if code, body := do("PUT", "/control/cam1/setting/"+tc.name, tc.body); code != tc.code {
			t.Errorf("%s %s: %d %s", tc.name, tc.body, code, body)
		}
	}
	if len(c.writes) != 1 {
		t.Errorf("writes %v, want only the night vision", c.writes)
	}
	if code, _ := do("GET", "/control/MISSING/nightvision", ""); code != 404 {
		t.Fatalf("missing: %d", code)
	}
	if code, _ := do("GET", "/control/bad-id/prowritable", ""); code != 400 {
		t.Fatalf("bad id: %d", code)
	}
}

func TestResetPositionHTTP(t *testing.T) {
	old, fresh := newFakeConn(0, 0), newFakeConn(0, 0)
	old.noAck = true
	o := &fakeOpener{conns: []*fakeConn{old, fresh}}
	p := &proxy{ctl: newControlBroker(o.open), hubs: map[string]*hub{}}
	for cam, want := range map[string]int{"cam1": 200, "missing": 404} {
		w := httptest.NewRecorder()
		p.routes().ServeHTTP(w, httptest.NewRequest("POST", "/control/"+cam+"/resetposition", nil))
		if w.Code != want {
			t.Errorf("%s: %d %s, want %d", cam, w.Code, w.Body, want)
		}
	}
	if fresh.resets != 1 {
		t.Errorf("%d resets, want 1", fresh.resets)
	}
}
