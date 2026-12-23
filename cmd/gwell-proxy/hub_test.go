package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

type fakeLister []string

func (f fakeLister) GetCameraList() ([]string, error) { return f, nil }

// fakeCamera is a session loop that sends an IDR every 10 frames at
// 50 fps until stop closes.
type fakeCamera struct {
	starts  atomic.Int32
	running atomic.Int32
	delay   time.Duration // before the first frame, like a handshake
}

func (c *fakeCamera) loop(_ string, newSink func() io.Writer, stop, _ <-chan struct{}) {
	c.starts.Add(1)
	c.running.Add(1)
	defer c.running.Add(-1)
	w := newSink()
	select {
	case <-stop:
		return
	case <-time.After(c.delay):
	}
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for i := 0; ; i++ {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		if i%10 == 0 {
			_, _ = w.Write(annexB(tSPS, tPPS, tIDR))
		} else {
			_, _ = w.Write(annexB(tP))
		}
	}
}

func newTestProxy(cam *fakeCamera, linger time.Duration) (*proxy, *httptest.Server) {
	p := &proxy{
		client:        fakeLister{"AABBCCDDEEFF"},
		loop:          cam.loop,
		linger:        linger,
		readerTimeout: time.Minute,
		fps:           15,
		hubs:          map[string]*hub{},
	}
	return p, httptest.NewServer(p.routes())
}

// openStream starts a GET and returns the body once headers arrive.
func openStream(t *testing.T, ctx context.Context, url string) *http.Response {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// readPackets reads TS packets until a video PES start with a key frame
// or until n packets.
func readUntilKey(t *testing.T, r io.Reader, n int) (tables int, gotKey bool) {
	t.Helper()
	buf := make([]byte, tsPacketSize)
	for range n {
		if _, err := io.ReadFull(r, buf); err != nil {
			t.Fatalf("read: %v", err)
		}
		pk := parseTS(t, buf)[0]
		switch {
		case pk.pid == tsPIDPAT:
			tables++
		case pk.pid == tsPIDVideo && pk.start:
			return tables, pk.af != nil && pk.af[0]&0x40 != 0
		}
	}
	return tables, false
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestServeStream_TablesWhileWaitingThenKeyFrame(t *testing.T) {
	cam := &fakeCamera{delay: 1200 * time.Millisecond}
	p, srv := newTestProxy(cam, time.Second)
	defer srv.Close()
	defer p.shutdown()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res := openStream(t, ctx, srv.URL+"/stream/aabbccddeeff")
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); res.StatusCode != 200 || ct != "video/mp2t" {
		t.Fatalf("status %d, content type %q", res.StatusCode, ct)
	}
	tables, key := readUntilKey(t, res.Body, 100)
	if tables < 3 {
		t.Errorf("PAT sent %d times before the first frame, want at least 3 (start and every %s)", tables, tableEvery)
	}
	if !key {
		t.Error("first frame is not a key frame")
	}
}

func TestServeStream_SharedLoopAndLinger(t *testing.T) {
	cam := &fakeCamera{}
	p, srv := newTestProxy(cam, 200*time.Millisecond)
	defer srv.Close()
	defer p.shutdown()

	ctx1, cancel1 := context.WithCancel(context.Background())
	res1 := openStream(t, ctx1, srv.URL+"/stream/AABBCCDDEEFF")
	readUntilKey(t, res1.Body, 1000)
	ctx2, cancel2 := context.WithCancel(context.Background())
	res2 := openStream(t, ctx2, srv.URL+"/stream/AABBCCDDEEFF")
	if _, key := readUntilKey(t, res2.Body, 1000); !key {
		t.Error("second reader did not start at a key frame")
	}
	if n := cam.starts.Load(); n != 1 {
		t.Errorf("loop started %d times for two readers, want 1", n)
	}

	cancel1()
	cancel2()
	res1.Body.Close()
	res2.Body.Close()

	// A reader that comes back inside the linger keeps the loop.
	time.Sleep(50 * time.Millisecond)
	ctx3, cancel3 := context.WithCancel(context.Background())
	res3 := openStream(t, ctx3, srv.URL+"/stream/AABBCCDDEEFF")
	readUntilKey(t, res3.Body, 1000)
	if n := cam.starts.Load(); n != 1 {
		t.Errorf("loop started %d times after a return inside the linger, want 1", n)
	}
	cancel3()
	res3.Body.Close()

	waitFor(t, "the loop to stop after the linger", func() bool { return cam.running.Load() == 0 })
	st := snapshotStatus().Cameras["AABBCCDDEEFF"]
	if !st.ActiveSince.IsZero() {
		t.Errorf("status still active after the linger: %+v", st)
	}

	// The next reader starts a new loop.
	ctx4, cancel4 := context.WithCancel(context.Background())
	defer cancel4()
	res4 := openStream(t, ctx4, srv.URL+"/stream/AABBCCDDEEFF")
	defer res4.Body.Close()
	readUntilKey(t, res4.Body, 1000)
	if n := cam.starts.Load(); n != 2 {
		t.Errorf("loop started %d times, want 2", n)
	}
	if snapshotStatus().Cameras["AABBCCDDEEFF"].ActiveSince.IsZero() {
		t.Error("status not active with a reader")
	}
}

func TestServeStream_UnknownCamera(t *testing.T) {
	cam := &fakeCamera{}
	p, srv := newTestProxy(cam, time.Second)
	defer srv.Close()
	defer p.shutdown()

	for path, want := range map[string]int{
		"/stream/112233445566": http.StatusNotFound,
		"/stream/bad%20id":     http.StatusBadRequest,
	} {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s: status %d, want %d", path, res.StatusCode, want)
		}
	}
	if n := cam.starts.Load(); n != 0 {
		t.Errorf("loop started %d times for unknown cameras", n)
	}
}

func TestHubPublish_SlowReaderSkipsToKey(t *testing.T) {
	h := newHub("SLOW", func(string, func() io.Writer, <-chan struct{}, <-chan struct{}) {}, time.Second, 15)
	r := &reader{frames: make(chan frame, 2), needKey: true}
	h.readers[r] = struct{}{}

	h.publish(frame{key: false}) // skipped: no key yet
	h.publish(frame{key: true})
	h.publish(frame{key: false})
	h.publish(frame{key: false}) // backlog full: drop, wait for a key
	h.publish(frame{key: false}) // still waiting
	if got := len(r.frames); got != 2 {
		t.Fatalf("backlog = %d, want 2", got)
	}
	<-r.frames
	<-r.frames
	h.publish(frame{key: false})
	if got := len(r.frames); got != 0 {
		t.Errorf("non-key frame delivered while waiting for a key")
	}
	h.publish(frame{key: true})
	if f := <-r.frames; !f.key {
		t.Error("reader did not restart at the key frame")
	}
}

// POST reconnect ends the wait of a loop, and is no error for a camera
// that has no loop.
func TestReconnect(t *testing.T) {
	woken := make(chan struct{})
	p := &proxy{hubs: map[string]*hub{}}
	h := newHub("AABBCCDDEEFF", func(_ string, _ func() io.Writer, stop, wake <-chan struct{}) {
		select {
		case <-stop:
		case <-wake:
			close(woken)
			<-stop
		}
	}, time.Hour, 15)
	p.hubs[h.id] = h
	h.attach()
	defer h.shutdown()

	post := func(id string) int {
		w := httptest.NewRecorder()
		p.routes().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/stream/"+id+"/reconnect", nil))
		return w.Code
	}
	waitFor(t, "the loop to wake", func() bool {
		if code := post("aabbccddeeff"); code != http.StatusNoContent {
			t.Fatalf("status %d", code)
		}
		select {
		case <-woken:
			return true
		default:
			return false
		}
	})
	if code := post("112233445566"); code != http.StatusNoContent {
		t.Errorf("unknown camera: %d", code)
	}
	if code := post("a-b"); code != http.StatusBadRequest {
		t.Errorf("bad id: %d", code)
	}
}

func TestHub_SessionLoopPanicRunsAgain(t *testing.T) {
	old := loopPanicDelay
	loopPanicDelay = time.Millisecond
	t.Cleanup(func() { loopPanicDelay = old })
	safe.SetReporter(func(string, any, []byte) {})
	t.Cleanup(func() { safe.SetReporter(nil) })

	var runs atomic.Int32
	again := make(chan struct{})
	h := newHub("PANIC", func(_ string, _ func() io.Writer, stop, _ <-chan struct{}) {
		if runs.Add(1) == 1 {
			panic("bad packet")
		}
		close(again)
		<-stop
	}, time.Hour, 15)
	h.attach()
	select {
	case <-again:
	case <-time.After(2 * time.Second):
		t.Fatalf("session loop did not run again, runs=%d", runs.Load())
	}
	h.shutdown()
}
