package gwell

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCtlConn is a net.Conn whose far end is a gdmFakeCam: every Write
// goes to the camera, and its replies come back through Read. No socket.
type fakeCtlConn struct {
	mu        sync.Mutex
	cam       *gdmFakeCam
	panicSend bool
	in        chan []byte
	closed    chan struct{}
	once      sync.Once
	rdl       time.Time
}

func newFakeCtlConn(t *testing.T) *fakeCtlConn {
	sk, pk := gdmTestKeys()
	clk := &gdmTestClock{t: time.Unix(1_000_000, 0)}
	return &fakeCtlConn{
		cam:    &gdmFakeCam{t: t, sk: sk, pk: pk, clk: clk, pending: -1},
		in:     make(chan []byte, 1024),
		closed: make(chan struct{}),
	}
}

func (f *fakeCtlConn) Read(b []byte) (int, error) {
	f.mu.Lock()
	dl := f.rdl
	f.mu.Unlock()
	var tc <-chan time.Time
	if !dl.IsZero() {
		t := time.NewTimer(time.Until(dl))
		defer t.Stop()
		tc = t.C
	}
	select {
	case <-f.closed:
		return 0, net.ErrClosed
	default:
	}
	select {
	case d := <-f.in:
		return copy(b, d), nil
	case <-f.closed:
		return 0, net.ErrClosed
	case <-tc:
		return 0, os.ErrDeadlineExceeded
	}
}

func (f *fakeCtlConn) Write(b []byte) (int, error) {
	select {
	case <-f.closed:
		return 0, net.ErrClosed
	default:
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cam.onSend(b)
	for _, d := range f.cam.queue {
		f.in <- d
	}
	f.cam.queue = nil
	return len(b), nil
}

func (f *fakeCtlConn) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

func (f *fakeCtlConn) LocalAddr() net.Addr  { return &net.UDPAddr{} }
func (f *fakeCtlConn) RemoteAddr() net.Addr { return &net.UDPAddr{} }
func (f *fakeCtlConn) SetDeadline(t time.Time) error {
	return f.SetReadDeadline(t)
}
func (f *fakeCtlConn) SetReadDeadline(t time.Time) error {
	f.mu.Lock()
	f.rdl = t
	f.mu.Unlock()
	return nil
}
func (f *fakeCtlConn) SetWriteDeadline(time.Time) error { return nil }

// locked runs fn with the camera state locked against the loop.
func (f *fakeCtlConn) locked(fn func(*gdmFakeCam)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f.cam)
}

const tCtlDevice = "AABBCCDDEEFF"

func startFakeControl(t *testing.T, devices []DeviceInfo) (*ControlSession, *fakeCtlConn) {
	t.Helper()
	f := newFakeCtlConn(t)
	var sq uint32 = 100
	env := gdmEnv{
		send: func(b []byte) {
			if f.panicSend {
				panic("send blew up")
			}
			_, _ = f.Write(b)
		},
		nextSqnum: func() uint32 { sq++; return sq },
		sessKey:   f.cam.sk, pwdKey: f.cam.pk,
		routingID: tGDMRoutingID, termID: tGDMTermID,
	}
	if devices == nil {
		devices = []DeviceInfo{{TID: 7, Name: "other"}, {TID: tGDMDevID, Name: tCtlDevice}}
	}
	cs := startControlSession(f, env, devices, time.Now)
	t.Cleanup(cs.Close)
	return cs, f
}

func TestControlSessionGetAddressesExactDevice(t *testing.T) {
	cs, f := startFakeControl(t, nil)
	f.locked(func(c *gdmFakeCam) { c.nvm = 0x0102 })
	r := cs.Control(bg, tCtlDevice, ControlRequest{Op: OpGet}, ControlOptions{})
	if r.Err != "" || r.Raw != 0x0102 {
		t.Fatalf("%+v", r)
	}
	if !cs.Alive() {
		t.Fatal("not alive after a get")
	}
}

func TestControlSessionRefusesInexactDevice(t *testing.T) {
	for name, devs := range map[string][]DeviceInfo{
		"unknown":   {{TID: tGDMDevID, Name: "someone-else"}},
		"ambiguous": {{TID: tGDMDevID, Name: tCtlDevice}, {TID: 9, Name: tCtlDevice}},
		"none":      {},
	} {
		t.Run(name, func(t *testing.T) {
			cs, f := startFakeControl(t, devs)
			for _, op := range []ControlOp{OpGet, OpSet} {
				r := cs.Control(bg, tCtlDevice, ControlRequest{Op: op, Mode: 2}, ControlOptions{})
				if r.Err != "device-not-exact" {
					t.Fatalf("%v: %+v", op, r)
				}
			}
			f.locked(func(c *gdmFakeCam) {
				if len(c.sent) != 0 {
					t.Fatalf("sent %v", c.sent)
				}
			})
		})
	}
}

func TestControlSessionWriteOnlyReturnsAfterAF(t *testing.T) {
	cs, f := startFakeControl(t, nil)
	f.locked(func(c *gdmFakeCam) { c.nvm = 0x0200 })
	r := cs.Control(bg, tCtlDevice, ControlRequest{Op: OpSet, Lens: LensPan, Mode: 1}, ControlOptions{WriteOnly: true})
	want := ControlResult{Raw: -1, BeforeRaw: 0x0200, Target: 0x0201, Accepted: "yes", Changed: true}
	if r != want {
		t.Fatalf("%+v", r)
	}
	f.locked(func(c *gdmFakeCam) {
		if len(c.aeFrames) != 1 || c.b7Count != 1 {
			t.Fatalf("ae=%d b7=%d", len(c.aeFrames), c.b7Count)
		}
	})
}

func TestControlSessionReadWaitOption(t *testing.T) {
	cs, f := startFakeControl(t, nil)
	f.locked(func(c *gdmFakeCam) { c.silentB7 = true })
	start := time.Now()
	r := cs.Control(bg, tCtlDevice, ControlRequest{Op: OpGet}, ControlOptions{ReadWait: 200 * time.Millisecond})
	if r.Err != "read-failed" || r.Detail != "no-b7-ack" {
		t.Fatalf("%+v", r)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("read wait not applied: %v", took)
	}
}

func TestControlSessionCloseFailsActiveJob(t *testing.T) {
	cs, f := startFakeControl(t, nil)
	f.locked(func(c *gdmFakeCam) { c.silentB7 = true })
	res := make(chan ControlResult, 1)
	go func() { res <- cs.Control(bg, tCtlDevice, ControlRequest{Op: OpSet, Mode: 2}, ControlOptions{}) }()
	for {
		n := 0
		f.locked(func(c *gdmFakeCam) { n = c.b7Count })
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cs.Close()
	r := <-res
	if r.Err != "session-lost" || r.Detail != "before-write" || r.Accepted != "no" {
		t.Fatalf("%+v", r)
	}
	select {
	case <-cs.done:
	default:
		t.Fatal("loop still running after Close")
	}
	if cs.Alive() {
		t.Fatal("alive after Close")
	}
	if r := cs.Control(bg, tCtlDevice, ControlRequest{Op: OpGet}, ControlOptions{}); r.Err != "session-lost" {
		t.Fatalf("after close: %+v", r)
	}
	cs.Close() // idempotent
}

func TestControlSessionPeerCloseEndsLoop(t *testing.T) {
	cs, f := startFakeControl(t, nil)
	f.Close()
	select {
	case <-cs.done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not exit")
	}
	if cs.Alive() {
		t.Fatal("alive after the socket died")
	}
}

func TestControlSessionPanicContained(t *testing.T) {
	cs, f := startFakeControl(t, nil)
	f.panicSend = true // read only by the loop after this (set before any job)
	r := cs.Control(bg, tCtlDevice, ControlRequest{Op: OpGet}, ControlOptions{})
	if r.Err != "internal" || r.Detail != "panic" {
		t.Fatalf("%+v", r)
	}
	if cs.Alive() {
		t.Fatal("alive after a panic")
	}
}

func TestControlSessionCallerTimeout(t *testing.T) {
	cs, f := startFakeControl(t, nil)
	f.locked(func(c *gdmFakeCam) { c.silentB7 = true })
	ctx, cancel := context.WithTimeout(bg, 100*time.Millisecond)
	defer cancel()
	r := cs.Control(ctx, tCtlDevice, ControlRequest{Op: OpSet, Mode: 2}, ControlOptions{})
	if r.Err != "internal" || r.Detail != "timeout" || r.Accepted != "no" {
		t.Fatalf("%+v", r)
	}
}

func TestOpenControlSessionRefusesWithoutServer(t *testing.T) {
	tok := &AccessToken{AccessID: 1}
	for _, cfg := range []ControlSessionConfig{
		{Token: nil, ServerAddr: "127.0.0.1:1"},
		{Token: tok, ServerAddr: ""},
	} {
		cs, err := OpenControlSession(bg, cfg)
		if cs != nil || !errors.Is(err, ErrControlHandshake) {
			t.Fatalf("%v %v", cs, err)
		}
		if strings.Contains(err.Error(), "127.0.0.1") {
			t.Fatal("address in error")
		}
		var he *ControlHandshakeError
		if !errors.As(err, &he) || he.Stage != "connect" {
			t.Fatalf("stage: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := OpenControlSession(ctx, ControlSessionConfig{Token: tok, ServerAddr: "127.0.0.1:1"}); !errors.Is(err, ErrControlHandshake) {
		t.Fatal(err)
	}
}

func TestSessionQuietLogger(t *testing.T) {
	var lines []string
	s := NewSession(SessionConfig{DeviceName: "x"})
	s.logf = func(f string, a ...any) { lines = append(lines, f) }
	s.printf("hello %d", 1)
	if len(lines) != 1 {
		t.Fatal("logf not used")
	}
	if s.Streaming() {
		t.Fatal("new session streaming")
	}
	var nilS *Session
	if nilS.Streaming() {
		t.Fatal("nil session streaming")
	}
}
