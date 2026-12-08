package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
)

// Wire fixtures (byte-exact, key order = struct order).
const (
	reqList          = `{"op":"list"}`
	reqGetRoof       = `{"op":"get","camera":"roof_duo"}`
	reqSetRoofBothOn = `{"op":"set","camera":"roof_duo","lens":"both","mode":"on"}`
	reqSetRoofPanOff = `{"op":"set","camera":"roof_duo","lens":"pan","mode":"off"}`

	repList            = `{"ok":true,"cameras":[{"camera":"roof_duo","lenses":2,"state":"streaming"},{"camera":"roof_duo_2","lenses":2,"state":"connecting"}]}`
	repGetRoofMixed    = `{"ok":true,"camera":"roof_duo","pan":"auto","fixed":"on","raw":512,"elapsed_ms":812}`
	repGetRoofSame     = `{"ok":true,"camera":"roof_duo","pan":"off","fixed":"off","raw":257,"elapsed_ms":640}`
	repSetOK           = `{"ok":true,"camera":"roof_duo","lens":"both","mode":"on","pan":"on","fixed":"on","raw":514,"before_raw":0,"changed":true,"confirmed":true,"accepted":"yes","elapsed_ms":17230}`
	repSetPanOK        = `{"ok":true,"camera":"roof_duo","lens":"pan","mode":"off","pan":"off","fixed":"on","raw":513,"before_raw":512,"changed":true,"confirmed":true,"accepted":"yes","elapsed_ms":14020}`
	repUnconfirmed     = `{"ok":false,"camera":"roof_duo","error":"unconfirmed","detail":"value-not-seen","accepted":"yes","pan":"auto","fixed":"auto","raw":0,"elapsed_ms":33950}`
	repNotStreaming    = `{"ok":false,"camera":"roof_duo_2","error":"not-streaming","detail":"connecting","accepted":"no","elapsed_ms":1}`
	repGetDown         = `{"ok":false,"camera":"roof_duo_2","error":"not-streaming","detail":"down","elapsed_ms":0}`
	repAFError         = `{"ok":false,"camera":"roof_duo","error":"af-error","detail":"af-err","code":7,"accepted":"no","pan":"auto","fixed":"auto","raw":0,"elapsed_ms":2300}`
	repWriteUnanswered = `{"ok":false,"camera":"roof_duo","error":"write-unanswered","detail":"no-af","accepted":"unknown","pan":"auto","fixed":"auto","raw":0,"elapsed_ms":7100}`
	repFallback        = `{"ok":false,"camera":"roof_duo","error":"device-not-exact","detail":"fallback-device","accepted":"no","elapsed_ms":0}`
	repBad             = `{"ok":false,"camera":"","error":"bad-request","detail":"unknown-field","elapsed_ms":0}`
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fakeCtl struct {
	ready     atomic.Bool
	fn        func(ctx context.Context, req gwell.ControlRequest) gwell.ControlResult
	calls     atomic.Int32
	active    atomic.Int32
	maxActive atomic.Int32
	last      gwell.ControlRequest
}

func (f *fakeCtl) ControlReady() bool { return f.ready.Load() }
func (f *fakeCtl) Control(ctx context.Context, req gwell.ControlRequest) gwell.ControlResult {
	f.calls.Add(1)
	n := f.active.Add(1)
	defer f.active.Add(-1)
	for {
		m := f.maxActive.Load()
		if n <= m || f.maxActive.CompareAndSwap(m, n) {
			break
		}
	}
	f.last = req
	return f.fn(ctx, req)
}

// result builds what gwell would return; raw -1 = no valid read.
func result(err, detail string, raw int, acc string) gwell.ControlResult {
	return gwell.ControlResult{Err: err, Detail: detail, Raw: raw, BeforeRaw: -1, Accepted: acc}
}

type logCap struct {
	mu    sync.Mutex
	lines []string
}

func (l *logCap) logf(format string, args ...interface{}) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
	l.mu.Unlock()
}

func (l *logCap) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// testIDs are values that must never reach a log line.
var testIDs = []string{"02AB34CD56EF", "0x1122334455667788", "1122334455667788", "1234605616436508552"}

func checkLogs(t *testing.T, l *logCap) {
	t.Helper()
	s := l.all()
	if strings.Contains(s, "{") {
		t.Fatalf("log contains JSON:\n%s", s)
	}
	for _, id := range testIDs {
		if strings.Contains(strings.ToLower(s), strings.ToLower(id)) {
			t.Fatalf("log contains an ID:\n%s", s)
		}
	}
}

type harness struct {
	reg   *registry
	srv   *controlServer
	clk   *fakeClock
	logs  *logCap
	roof  *fakeCtl
	roof2 *fakeCtl
}

func newHarness(t *testing.T) *harness {
	h := &harness{reg: newRegistry(), clk: &fakeClock{t: time.Unix(5_000_000, 0)}, logs: &logCap{}}
	h.roof, h.roof2 = &fakeCtl{}, &fakeCtl{}
	h.roof.ready.Store(true)
	h.reg.setSession("roof_duo", h.roof)
	h.reg.setSession("roof_duo_2", h.roof2)
	h.srv = newControlServer(h.reg, nil, "", h.clk.now, h.logs.logf)
	t.Cleanup(func() { checkLogs(t, h.logs) })
	return h
}

// takes makes a fake Control that spends ms of fake time and returns r.
func (h *harness) takes(ms int, r gwell.ControlResult) func(context.Context, gwell.ControlRequest) gwell.ControlResult {
	return func(context.Context, gwell.ControlRequest) gwell.ControlResult {
		h.clk.add(time.Duration(ms) * time.Millisecond)
		return r
	}
}

func (h *harness) do(line string) string {
	reply, ll := h.srv.handle([]byte(line+"\n"), false)
	if ll != "" {
		h.logs.logf("%s", ll)
	}
	return strings.TrimSuffix(string(reply), "\n")
}

func TestControlFixtures(t *testing.T) {
	ok := func(raw, before int, changed bool) gwell.ControlResult {
		return gwell.ControlResult{Raw: raw, BeforeRaw: before, Accepted: "yes", Changed: changed, Confirmed: true}
	}
	afErr := result("af-error", "af-err", 0, "no")
	afErr.Code = 7
	for _, tc := range []struct {
		name, req, want string
		setup           func(h *harness)
	}{
		{"list", reqList, repList, nil},
		{"get-mixed", reqGetRoof, repGetRoofMixed, func(h *harness) {
			h.roof.fn = h.takes(812, gwell.ControlResult{Raw: 512, BeforeRaw: -1})
		}},
		{"get-same", reqGetRoof, repGetRoofSame, func(h *harness) {
			h.roof.fn = h.takes(640, gwell.ControlResult{Raw: 257, BeforeRaw: -1})
		}},
		{"set-ok", reqSetRoofBothOn, repSetOK, func(h *harness) { h.roof.fn = h.takes(17230, ok(514, 0, true)) }},
		{"set-pan-ok", reqSetRoofPanOff, repSetPanOK, func(h *harness) { h.roof.fn = h.takes(14020, ok(513, 512, true)) }},
		{"unconfirmed", reqSetRoofBothOn, repUnconfirmed, func(h *harness) {
			h.roof.fn = h.takes(33950, result("unconfirmed", "value-not-seen", 0, "yes"))
		}},
		{"not-streaming", `{"op":"set","camera":"roof_duo_2","lens":"both","mode":"on"}`, repNotStreaming, func(h *harness) {
			h.roof2.fn = h.takes(1, result("not-streaming", "connecting", -1, "no"))
		}},
		{"get-down", `{"op":"get","camera":"roof_duo_2"}`, repGetDown, func(h *harness) {
			h.reg.setSession("roof_duo_2", nil)
		}},
		{"af-error", reqSetRoofBothOn, repAFError, func(h *harness) { h.roof.fn = h.takes(2300, afErr) }},
		{"write-unanswered", reqSetRoofBothOn, repWriteUnanswered, func(h *harness) {
			h.roof.fn = h.takes(7100, result("write-unanswered", "no-af", 0, "unknown"))
		}},
		{"fallback", reqSetRoofBothOn, repFallback, func(h *harness) {
			h.roof.fn = h.takes(0, result("device-not-exact", "fallback-device", -1, "no"))
		}},
		{"bad", `{"op":"list","extra":"1"}`, repBad, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if tc.setup != nil {
				tc.setup(h)
			}
			if got := h.do(tc.req); got != tc.want {
				t.Fatalf("\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestControlRequestMapping(t *testing.T) {
	h := newHarness(t)
	h.roof.fn = h.takes(0, gwell.ControlResult{Raw: 0, BeforeRaw: -1})
	for _, tc := range []struct {
		line string
		want gwell.ControlRequest
	}{
		{reqGetRoof, gwell.ControlRequest{Op: gwell.OpGet, Lens: gwell.LensBoth}},
		{`{"op":"get","camera":"roof_duo","lens":"fixed"}`, gwell.ControlRequest{Op: gwell.OpGet, Lens: gwell.LensFixed}},
		{`{"op":"set","camera":"roof_duo","lens":"fixed","mode":"auto"}`, gwell.ControlRequest{Op: gwell.OpSet, Lens: gwell.LensFixed, Mode: 0}},
		{reqSetRoofPanOff, gwell.ControlRequest{Op: gwell.OpSet, Lens: gwell.LensPan, Mode: 1}},
		{reqSetRoofBothOn, gwell.ControlRequest{Op: gwell.OpSet, Lens: gwell.LensBoth, Mode: 2}},
	} {
		h.do(tc.line)
		if h.roof.last != tc.want {
			t.Errorf("%s -> %+v", tc.line, h.roof.last)
		}
	}
}

func TestControlBadRequests(t *testing.T) {
	h := newHarness(t)
	h.roof.fn = func(context.Context, gwell.ControlRequest) gwell.ControlResult {
		t.Fatal("Control called for a bad request")
		return gwell.ControlResult{}
	}
	for _, tc := range []struct{ line, cam, detail, acc string }{
		{`not json`, "", "not-json", ""},
		{``, "", "not-json", ""},
		{`{"op":"get","camera":"roof_duo"} x`, "", "not-json", ""},
		{`{"op":"get","camera":"roof_duo"}{}`, "", "not-json", ""},
		{`{"op":"get","camera":5}`, "", "not-json", ""},
		{`{"op":"get","camera":"roof_duo","verbose":"1"}`, "", "unknown-field", ""},
		{`{"op":"reboot","camera":"roof_duo"}`, "", "bad-op", ""},
		{`{"camera":"roof_duo"}`, "", "bad-op", ""},
		{`{"op":"get","camera":"../etc"}`, "", "bad-camera", ""},
		{`{"op":"get"}`, "", "bad-camera", ""},
		{`{"op":"set","camera":"` + strings.Repeat("a", 65) + `","lens":"pan","mode":"on"}`, "", "bad-camera", "no"},
		{`{"op":"get","camera":"roof_duo","lens":"left"}`, "roof_duo", "bad-lens", ""},
		{`{"op":"set","camera":"roof_duo","lens":"both","mode":"ir"}`, "roof_duo", "bad-mode", "no"},
		{`{"op":"set","camera":"roof_duo","lens":"both"}`, "roof_duo", "bad-mode", "no"},
		{`{"op":"set","camera":"roof_duo","mode":"on"}`, "roof_duo", "missing-lens", "no"},
		{`{"op":"get","camera":"roof_duo","mode":"on"}`, "roof_duo", "bad-mode", ""},
	} {
		got := h.do(tc.line)
		want := fmt.Sprintf(`{"ok":false,"camera":%q,"error":"bad-request","detail":%q,`, tc.cam, tc.detail)
		if tc.acc != "" {
			want += fmt.Sprintf(`"accepted":%q,`, tc.acc)
		}
		want += `"elapsed_ms":0}`
		if got != want {
			t.Errorf("%s\n got %s\nwant %s", tc.line, got, want)
		}
	}
	// A plausible device ID as the camera name: unknown-camera, not logged.
	got := h.do(`{"op":"set","camera":"02AB34CD56EF","lens":"both","mode":"on"}`)
	if got != `{"ok":false,"camera":"02AB34CD56EF","error":"unknown-camera","detail":"not-served","accepted":"no","elapsed_ms":0}` {
		t.Fatal(got)
	}
	if reply, _ := h.srv.handle(nil, true); !strings.Contains(string(reply), `"detail":"line-too-long"`) {
		t.Fatal(string(reply))
	}
}

func TestReadLineLimit(t *testing.T) {
	for _, tc := range []struct {
		in      string
		tooLong bool
	}{
		{strings.Repeat("a", 4095) + "\n", false},
		{strings.Repeat("a", 4096) + "\n", true},
		{strings.Repeat("a", 4096), true},
		{strings.Repeat("a", 9000) + "\n", true},
		{"short-no-newline", false},
	} {
		_, tl := readLine(strings.NewReader(tc.in))
		if tl != tc.tooLong {
			t.Errorf("len %d: tooLong=%v", len(tc.in), tl)
		}
	}
}

func TestControlErrorRepliesCarryCodeAndValue(t *testing.T) {
	h := newHarness(t)
	r := result("ack-code", "ae-ack", 0x0201, "no")
	r.Code = 4
	h.roof.fn = h.takes(5, r)
	if got := h.do(reqSetRoofBothOn); got != `{"ok":false,"camera":"roof_duo","error":"ack-code","detail":"ae-ack","code":4,"accepted":"no","pan":"off","fixed":"on","raw":513,"elapsed_ms":5}` {
		t.Fatal(got)
	}
	// A get error carries no accepted.
	h.roof.fn = h.takes(8000, result("read-failed", "no-b7-ack", -1, ""))
	if got := h.do(reqGetRoof); got != `{"ok":false,"camera":"roof_duo","error":"read-failed","detail":"no-b7-ack","elapsed_ms":8000}` {
		t.Fatal(got)
	}
	// Session lost after the write: unknown.
	h.roof.fn = h.takes(3, result("session-lost", "after-write", 0, "unknown"))
	if got := h.do(reqSetRoofBothOn); !strings.Contains(got, `"error":"session-lost","detail":"after-write","accepted":"unknown"`) {
		t.Fatal(got)
	}
}

func TestControlWritePending(t *testing.T) {
	h := newHarness(t)
	sent := func(err, detail string, raw int, acc string, target int) gwell.ControlResult {
		r := result(err, detail, raw, acc)
		r.Target = target
		return r
	}
	panOK := gwell.ControlResult{Raw: 0x0201, BeforeRaw: 0x0202, Target: 0x0201, Accepted: "yes", Changed: true, Confirmed: true}
	refused := func(step string) {
		t.Helper()
		calls := h.roof.calls.Load()
		if got := h.do(reqSetRoofPanOff); !strings.Contains(got, `"error":"write-pending","detail":"unconfirmed-write","accepted":"no"`) {
			t.Fatalf("%s: %s", step, got)
		}
		if h.roof.calls.Load() != calls {
			t.Fatalf("%s: write-pending still called Control", step)
		}
	}
	allowed := func(step string) {
		t.Helper()
		h.roof.fn = h.takes(1, panOK)
		if got := h.do(reqSetRoofPanOff); !strings.HasPrefix(got, `{"ok":true`) {
			t.Fatalf("%s: %s", step, got)
		}
	}
	get := func(raw int) {
		t.Helper()
		h.roof.fn = h.takes(1, gwell.ControlResult{Raw: raw, BeforeRaw: -1, Target: -1})
		if got := h.do(reqGetRoof); !strings.HasPrefix(got, `{"ok":true`) {
			t.Fatal(got)
		}
	}

	// Unconfirmed 'both on' (target 0x0202) sets the hold.
	h.roof.fn = h.takes(100, sent("unconfirmed", "value-not-seen", 0, "yes", 0x0202))
	h.do(reqSetRoofBothOn)
	refused("after unconfirmed")
	// A stale ok read (the OLD value) must not clear it: that read is
	// exactly what the hold distrusts.
	get(0)
	refused("after stale get")
	// A read that shows the written value proves it landed.
	get(0x0202)
	allowed("after get of the target")

	// write-unanswered (accepted unknown) sets it again; it expires after 30 s.
	h.roof.fn = h.takes(1, sent("write-unanswered", "no-af", 0x0201, "unknown", 0x0202))
	h.do(reqSetRoofBothOn)
	refused("after write-unanswered")
	h.clk.add(controlPendingHold)
	allowed("after expiry")

	// msg-id-mismatch is accepted unknown, so it holds too.
	h.roof.fn = h.takes(1, sent("msg-id-mismatch", "af-msg-id", 0x0201, "unknown", 0x0202))
	h.do(reqSetRoofBothOn)
	refused("after msg-id-mismatch")
	// A confirmed 'both' set supersedes the pending write.
	h.roof.fn = h.takes(1, gwell.ControlResult{Raw: 0x0202, BeforeRaw: 0x0201, Target: 0x0202, Accepted: "yes", Changed: true, Confirmed: true})
	h.do(reqSetRoofBothOn)
	allowed("after confirmed both set")

	// Unknown written value (-1): no read can clear it, only expiry.
	h.roof.fn = h.takes(1, sent("session-lost", "after-write", -1, "unknown", -1))
	h.do(reqSetRoofBothOn)
	get(0x0202)
	get(0)
	refused("unknown target")
	h.clk.add(controlPendingHold)
	allowed("unknown target, after expiry")

	// A refused write (accepted no) does not set it.
	h.roof.fn = h.takes(1, sent("af-error", "af-err", 0x0201, "no", 0x0202))
	h.do(reqSetRoofBothOn)
	allowed("after refused write")
}

func TestControlBusyAndSerialised(t *testing.T) {
	h := newHarness(t)
	h.srv.lockWait = 50 * time.Millisecond
	release := make(chan struct{})
	h.roof.fn = func(context.Context, gwell.ControlRequest) gwell.ControlResult {
		<-release
		return gwell.ControlResult{Raw: 0, BeforeRaw: -1}
	}
	first := make(chan string, 1)
	go func() { first <- h.do(reqGetRoof) }()
	for h.roof.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if got := h.do(reqSetRoofBothOn); !strings.Contains(got, `"error":"busy","detail":"lock-wait","accepted":"no"`) {
		t.Fatal(got)
	}
	// list takes no lock; another camera is not blocked.
	if got := h.do(reqList); !strings.HasPrefix(got, `{"ok":true`) {
		t.Fatal(got)
	}
	h.reg.setSession("roof_duo_2", nil)
	if got := h.do(`{"op":"get","camera":"roof_duo_2"}`); !strings.Contains(got, `"detail":"down"`) {
		t.Fatal(got)
	}
	close(release)
	<-first

	// Many concurrent requests to one camera: Control never overlaps.
	h.srv.lockWait = 10 * time.Second
	h.roof.fn = func(context.Context, gwell.ControlRequest) gwell.ControlResult {
		time.Sleep(2 * time.Millisecond)
		return gwell.ControlResult{Raw: 0, BeforeRaw: -1}
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := h.do(reqGetRoof); !strings.HasPrefix(got, `{"ok":true`) {
				t.Error(got)
			}
		}()
	}
	wg.Wait()
	if h.roof.maxActive.Load() != 1 {
		t.Fatalf("max concurrent Control calls %d", h.roof.maxActive.Load())
	}
}

// Requests for different cameras run at the same time (each camera's
// lock is its own), and the write-pending hold is per camera.
func TestControlDifferentCamerasRunTogether(t *testing.T) {
	h := newHarness(t)
	h.roof2.ready.Store(true)
	var entered sync.WaitGroup
	entered.Add(2)
	both := make(chan struct{})
	go func() { entered.Wait(); close(both) }()
	meet := func(context.Context, gwell.ControlRequest) gwell.ControlResult {
		entered.Done()
		select {
		case <-both:
			return gwell.ControlResult{Raw: 0x0202, BeforeRaw: 0, Target: 0x0202, Accepted: "unknown", Err: "write-unanswered", Detail: "no-af"}
		case <-time.After(2 * time.Second):
			return gwell.ControlResult{Err: "internal", Detail: "timeout", Raw: -1, BeforeRaw: -1, Target: -1, Accepted: "no"}
		}
	}
	h.roof.fn, h.roof2.fn = meet, meet
	var wg sync.WaitGroup
	got := make([]string, 2)
	for i, line := range []string{reqSetRoofBothOn, `{"op":"set","camera":"roof_duo_2","lens":"both","mode":"on"}`} {
		wg.Add(1)
		go func(i int, line string) {
			defer wg.Done()
			got[i] = h.do(line)
		}(i, line)
	}
	wg.Wait()
	for _, g := range got {
		if !strings.Contains(g, `"error":"write-unanswered"`) {
			t.Fatalf("the two cameras' requests did not overlap: %s", g)
		}
	}
	// Both cameras now hold. Clearing one camera's hold leaves the other's.
	h.roof2.fn = h.takes(1, gwell.ControlResult{Raw: 0x0202, BeforeRaw: -1, Target: -1})
	if g := h.do(`{"op":"get","camera":"roof_duo_2"}`); !strings.HasPrefix(g, `{"ok":true`) {
		t.Fatal(g)
	}
	h.roof2.fn = h.takes(1, gwell.ControlResult{Raw: 0x0201, BeforeRaw: 0x0202, Target: 0x0201, Accepted: "yes", Changed: true, Confirmed: true})
	if g := h.do(`{"op":"set","camera":"roof_duo_2","lens":"pan","mode":"off"}`); !strings.HasPrefix(g, `{"ok":true`) {
		t.Fatalf("hold not cleared for the camera whose read showed the target: %s", g)
	}
	if g := h.do(reqSetRoofPanOff); !strings.Contains(g, `"error":"write-pending"`) {
		t.Fatalf("one camera's read cleared another camera's hold: %s", g)
	}
}

func TestControlTimeoutsAndShutdown(t *testing.T) {
	h := newHarness(t)
	var deadline time.Duration
	h.roof.fn = func(ctx context.Context, req gwell.ControlRequest) gwell.ControlResult {
		d, _ := ctx.Deadline()
		deadline = time.Until(d)
		return gwell.ControlResult{Raw: 0, BeforeRaw: -1}
	}
	h.do(reqGetRoof)
	if deadline > controlGetCap || deadline < controlGetCap-time.Second {
		t.Fatalf("get cap %v", deadline)
	}
	h.do(reqSetRoofBothOn)
	if deadline > controlSetCap || deadline < controlSetCap-time.Second {
		t.Fatalf("set cap %v", deadline)
	}
	// Server shutdown while Control waits: session-lost/shutdown, accepted kept.
	h.roof.fn = func(ctx context.Context, req gwell.ControlRequest) gwell.ControlResult {
		<-ctx.Done()
		return result("internal", "timeout", -1, "unknown")
	}
	done := make(chan string, 1)
	go func() { done <- h.do(reqSetRoofBothOn) }()
	for h.roof.active.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	h.srv.cancel()
	if got := <-done; !strings.Contains(got, `"error":"session-lost","detail":"shutdown","accepted":"unknown"`) {
		t.Fatal(got)
	}
}

func TestControlPanicIsInternal(t *testing.T) {
	h := newHarness(t)
	h.roof.fn = func(context.Context, gwell.ControlRequest) gwell.ControlResult { panic("boom") }
	if got := h.do(reqSetRoofBothOn); got != `{"ok":false,"camera":"roof_duo","error":"internal","detail":"panic","accepted":"no","elapsed_ms":0}` {
		t.Fatal(got)
	}
	// The semaphore was released.
	h.roof.fn = h.takes(0, gwell.ControlResult{Raw: 0, BeforeRaw: -1})
	h.srv.lockWait = 10 * time.Millisecond
	if got := h.do(reqGetRoof); !strings.HasPrefix(got, `{"ok":true`) {
		t.Fatal(got)
	}
}

func TestControlLogLines(t *testing.T) {
	h := newHarness(t)
	h.roof.fn = h.takes(17230, gwell.ControlResult{Raw: 514, BeforeRaw: 0, Accepted: "yes", Changed: true, Confirmed: true})
	h.do(reqList)
	h.do(reqSetRoofBothOn)
	h.do(`{"op":"get","camera":"02AB34CD56EF"}`)
	h.do(`{"op":"get","camera":"roof_duo","x":"{0x1122334455667788}"}`)
	want := "gwell-control: roof_duo set lens=both mode=on -> ok confirmed 17.2s\n" +
		"gwell-control: - get -> unknown-camera/not-served\n" +
		"gwell-control: - ? -> bad-request/unknown-field"
	if got := h.logs.all(); got != want {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
}

func TestRegistry(t *testing.T) {
	r := newRegistry()
	r.add("")
	r.setSession("", &fakeCtl{})
	r.add("b_cam")
	r.add("a_cam")
	r.add("a_cam")
	if got := fmt.Sprint(r.list()); got != "[{a_cam 2 down} {b_cam 2 down}]" {
		t.Fatal(got)
	}
	s1, s2 := &fakeCtl{}, &fakeCtl{}
	r.setSession("a_cam", s1)
	r.setSession("a_cam", s2)
	r.clearSession("a_cam", s1) // stale session ending: no effect
	if r.session(r.get("a_cam")) != s2 {
		t.Fatal("clear of a stale session removed the live one")
	}
	r.clearSession("a_cam", s2)
	if r.session(r.get("a_cam")) != nil {
		t.Fatal("not cleared")
	}
}

// ---------------------------------------------------------------------
// Socket lifecycle (real unix sockets in short /tmp dirs).
// ---------------------------------------------------------------------

func shortDir(t *testing.T) string {
	d, err := os.MkdirTemp("/tmp", "gc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func roundTrip(t *testing.T, path, line string) string {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	got, _ := bufio.NewReader(c).ReadString('\n')
	return got
}

func TestControlSocketLifecycle(t *testing.T) {
	dir := shortDir(t)
	logs := &logCap{}
	reg := newRegistry()
	f := &fakeCtl{}
	f.ready.Store(true)
	f.fn = func(context.Context, gwell.ControlRequest) gwell.ControlResult {
		return gwell.ControlResult{Raw: 512, BeforeRaw: -1}
	}
	reg.setSession("roof_duo", f)

	// A stale socket from a previous run is replaced.
	path := filepath.Join(dir, controlSockName)
	stale, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()

	srv := startControlServer(reg, dir, logs.logf)
	if srv == nil {
		t.Fatalf("not started: %s", logs.all())
	}
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v err %v", fi.Mode(), err)
	}
	got := roundTrip(t, path, reqGetRoof+"\n")
	if !strings.HasPrefix(got, `{"ok":true,"camera":"roof_duo","pan":"auto","fixed":"on","raw":512,"elapsed_ms":`) || !strings.HasSuffix(got, "}\n") {
		t.Fatal(got)
	}
	// Half-close without a newline still gets one reply.
	c, _ := net.Dial("unix", path)
	c.Write([]byte(reqList))
	c.(*net.UnixConn).CloseWrite()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	line, _ := bufio.NewReader(c).ReadString('\n')
	c.Close()
	if !strings.HasPrefix(line, `{"ok":true,"cameras":[`) {
		t.Fatal(line)
	}
	// Over-long line.
	if got := roundTrip(t, path, strings.Repeat(" ", 5000)+"\n"); !strings.Contains(got, `"line-too-long"`) {
		t.Fatal(got)
	}
	srv.stop()
	srv.stop()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("socket left behind after stop")
	}
	checkLogs(t, logs)
}

func TestControlSocketRefusals(t *testing.T) {
	logs := &logCap{}
	reg := newRegistry()

	if startControlServer(reg, "", logs.logf) != nil || logs.all() != "gwell-control: disabled (STATE_DIR not set)" {
		t.Fatal(logs.all())
	}

	long := "/tmp/" + strings.Repeat("d", 90)
	logs.lines = nil
	if startControlServer(reg, long, logs.logf) != nil || !strings.Contains(logs.all(), "disabled (socket path is") {
		t.Fatal(logs.all())
	}
	if strings.Contains(logs.all(), long) {
		t.Fatal("path logged")
	}

	dir := shortDir(t)
	path := filepath.Join(dir, controlSockName)
	if err := os.WriteFile(path, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	logs.lines = nil
	if startControlServer(reg, dir, logs.logf) != nil {
		t.Fatal("started over a regular file")
	}
	if logs.all() != "gwell-control: gwell-control.sock exists and is not a socket; control disabled" {
		t.Fatal(logs.all())
	}
	if b, _ := os.ReadFile(path); string(b) != "keep" {
		t.Fatal("regular file touched")
	}

	logs.lines = nil
	if startControlServer(reg, filepath.Join(dir, "nope"), logs.logf) != nil || !strings.HasPrefix(logs.all(), "gwell-control: listen failed (") {
		t.Fatal(logs.all())
	}
	if strings.Contains(logs.all(), dir) {
		t.Fatal("path logged")
	}
	checkLogs(t, logs)
}

func TestControlStopDoesNotWaitOnIdleClient(t *testing.T) {
	dir := shortDir(t)
	logs := &logCap{}
	srv := startControlServer(newRegistry(), dir, logs.logf)
	if srv == nil {
		t.Fatal(logs.all())
	}
	c, err := net.Dial("unix", filepath.Join(dir, controlSockName))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for len(srv.conns) == 0 {
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	srv.stop()
	if took := time.Since(start); took > time.Second {
		t.Fatalf("stop waited %v on an idle client", took)
	}
}

func TestControlConnectionCap(t *testing.T) {
	dir := shortDir(t)
	logs := &logCap{}
	reg := newRegistry()
	srv := startControlServer(reg, dir, logs.logf)
	if srv == nil {
		t.Fatal(logs.all())
	}
	defer srv.stop()
	path := filepath.Join(dir, controlSockName)
	// Fill every slot with idle connections that never send a line.
	var idle []net.Conn
	for i := 0; i < controlMaxConns; i++ {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		idle = append(idle, c)
	}
	for len(srv.conns) < controlMaxConns {
		time.Sleep(time.Millisecond)
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte(reqList + "\n"))
	if got, _ := bufio.NewReader(c).ReadString('\n'); got != "" {
		t.Fatalf("over-cap connection got a reply: %s", got)
	}
	c.Close()
	for _, c := range idle {
		c.Close()
	}
}

func TestPreRegisterRetries(t *testing.T) {
	reg := newRegistry()
	n := 0
	flaky := func(string) (*shimDeviceInfo, error) {
		n++
		if n < 3 {
			return nil, errors.New("shim")
		}
		return &shimDeviceInfo{StreamName: "roof_duo"}, nil
	}
	if !preRegister(reg, flaky, "x", 3, 0) || !reg.has("roof_duo") || n != 3 {
		t.Fatalf("n=%d", n)
	}
	n = 0
	down := func(string) (*shimDeviceInfo, error) { n++; return nil, errors.New("shim") }
	if preRegister(reg, down, "y", 3, 0) || n != 3 || len(reg.list()) != 1 {
		t.Fatalf("n=%d", n)
	}
}
