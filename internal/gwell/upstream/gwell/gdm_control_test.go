package gwell

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------
// Fake clock, fake camera, harness. UDP is never touched: env.send hands
// every datagram to the fake camera, which queues its replies; the test
// goroutine plays the session goroutine (tick, wants, onDatagram).
// ---------------------------------------------------------------------

type gdmTestClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *gdmTestClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *gdmTestClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type gdmFakeCam struct {
	t      *testing.T
	sk, pk *RC5Key
	clk    *gdmTestClock

	nvm        int64         // value the camera reports
	pending    int64         // value written, visible from pendingAt (-1 none)
	pendingAt  time.Time     //
	applyDelay time.Duration // write -> visible in reads (live: ~10 s)

	silentB7  bool   // no ACK and no 0xB8
	silentB8  bool   // ACK but no 0xB8
	b7AckCode uint16 // nonzero: ACK with this code, no 0xB8
	b8Err     uint16 // nonzero: 0xB8 error reply
	jsonBody  string // overrides the 0xB8 JSON
	fragB8    bool   // deliver the 0xB8 as 0x70 fragments

	silentAE  bool   // no ACK, no 0xAF
	noAF      bool   // ACK but no 0xAF
	aeAckCode uint16 // nonzero: ACK with this code, no 0xAF
	afErr     uint16
	afMsgXor  uint32

	queue    [][]byte
	sent     []string // "size/sub" of everything the controller sent
	aeFrames [][]byte // decrypted 0xAE frames
	b7Count  int
	fragAcks int
}

func (cam *gdmFakeCam) valueNow() int64 {
	if cam.pending >= 0 && !cam.clk.now().Before(cam.pendingAt) {
		cam.nvm, cam.pending = cam.pending, -1
	}
	return cam.nvm
}

func (cam *gdmFakeCam) onSend(b []byte) {
	if b[0] == gdmProtoFrag {
		cam.sent = append(cam.sent, fmt.Sprintf("%d/frag-ack", len(b)))
		cam.fragAcks++
		return
	}
	cam.sent = append(cam.sent, fmt.Sprintf("%d/%02x", len(b), b[1]))
	d := append([]byte(nil), b...)
	if !DecryptFrameMode2(d, cam.sk, cam.pk) {
		cam.t.Errorf("controller frame sub %02x failed chkval", b[1])
		return
	}
	if gdmU32(d[20:24])&gdmFlagAck != 0 {
		return
	}
	sq := gdmU32(d[12:16])
	switch d[1] {
	case gdmSubRead:
		cam.b7Count++
		if gdmU64(d[24:32]) != tGDMDevID || string(d[38:38+11]) != gdmLeafProWritable {
			cam.t.Errorf("0xB7 dst/leaf")
		}
		if cam.silentB7 {
			return
		}
		cam.queue = append(cam.queue, gdmBuildBitAck(gdmSubRead, tGDMRoutingID, sq, cam.b7AckCode, cam.sk, cam.pk))
		if cam.b7AckCode != 0 || cam.silentB8 {
			return
		}
		js := cam.jsonBody
		if js == "" {
			raw, _ := json.Marshal(map[string]interface{}{"ProWritable": map[string]interface{}{
				"videoSetting": map[string]interface{}{"setVal": map[string]interface{}{"nightViewMode": cam.valueNow()}}}})
			js = string(raw)
		}
		b8 := gdmBuildB8Plain(sq, []byte(js))
		if cam.b8Err != 0 {
			b8 = gdmBuildB8Plain(sq, nil)
			b8[36], b8[37] = byte(cam.b8Err), byte(cam.b8Err>>8)
			b8[32] = 0
		}
		gdmEncryptRespMode2(b8, cam.sk, cam.pk)
		if !cam.fragB8 {
			cam.queue = append(cam.queue, b8)
			return
		}
		parts := gdmSplit(b8, 32)
		for i, p := range parts {
			cam.queue = append(cam.queue, gdmBuildFragment(tGDMPeerID, sq+9000, uint16(len(b8)), uint8(len(parts)), uint8(i), false, p, uint16(0x300+i)))
		}
	case gdmSubWrite:
		cam.aeFrames = append(cam.aeFrames, d)
		if cam.silentAE {
			return
		}
		cam.queue = append(cam.queue, gdmBuildBitAck(gdmSubWrite, tGDMRoutingID, sq, cam.aeAckCode, cam.sk, cam.pk))
		if cam.aeAckCode != 0 || cam.noAF {
			return
		}
		af := gdmAFPlain(sq, gdmU32(d[32:36])^cam.afMsgXor, cam.afErr)
		gdmEncryptRespMode2(af, cam.sk, cam.pk)
		cam.queue = append(cam.queue, af)
		if gdmWriteErrOK(cam.afErr) {
			end := 50 + int(d[39]) + 1
			v, err := strconv.ParseInt(string(d[end:end+int(gdmU16(d[40:42]))]), 10, 64)
			if err != nil {
				cam.t.Errorf("value text: %v", err)
			}
			cam.pending, cam.pendingAt = v, cam.clk.now().Add(cam.applyDelay)
		}
	}
}

type gdmHarness struct {
	t         *testing.T
	c         *gdmControl
	cam       *gdmFakeCam
	clk       *gdmTestClock
	sq        uint32
	unclaimed int
	panicSend bool
}

func newGDMHarness(t *testing.T, edit func(*gdmEnv)) *gdmHarness {
	sk, pk := gdmTestKeys()
	clk := &gdmTestClock{t: time.Unix(1_000_000, 0)}
	h := &gdmHarness{t: t, clk: clk, sq: 100}
	h.cam = &gdmFakeCam{t: t, sk: sk, pk: pk, clk: clk, pending: -1}
	h.c = newGDMControl(clk.now)
	env := gdmEnv{
		send: func(b []byte) {
			if h.panicSend {
				panic("send blew up")
			}
			h.cam.onSend(b)
		},
		nextSqnum: func() uint32 { h.sq++; return h.sq },
		sessKey:   sk, pwdKey: pk,
		routingID: tGDMRoutingID, termID: tGDMTermID, dstTID: tGDMDevID, exact: true,
	}
	if edit != nil {
		edit(&env)
	}
	h.c.arm(env)
	return h
}

// step is one streamLoop iteration: tick, then every queued reply, then
// 100 ms of fake time.
func (h *gdmHarness) step() {
	h.c.tick()
	for len(h.cam.queue) > 0 {
		d := h.cam.queue[0]
		h.cam.queue = h.cam.queue[1:]
		if h.c.wants(d) {
			h.c.onDatagram(d)
		} else {
			h.unclaimed++
		}
	}
	h.clk.advance(100 * time.Millisecond)
}

// run issues req from another goroutine and plays the session goroutine
// until the result arrives. hook (optional) runs before each step.
func (h *gdmHarness) run(ctx context.Context, req ControlRequest, hook func(i int)) ControlResult {
	h.t.Helper()
	res := make(chan ControlResult, 1)
	go func() { res <- h.c.control(ctx, req) }()
	real := time.Now().Add(10 * time.Second)
	// Let the job reach the queue (or the call return) before fake time
	// starts moving.
	for len(h.c.jobs) == 0 && len(res) == 0 && time.Now().Before(real) {
		runtime.Gosched()
	}
	for i := 0; ; i++ {
		select {
		case r := <-res:
			gdmCheckNoLeak(h.t, fmt.Sprintf("%+v", r))
			return r
		default:
		}
		if time.Now().After(real) {
			h.t.Fatal("no result")
		}
		if hook != nil {
			hook(i)
		}
		h.step()
		runtime.Gosched()
	}
}

func (h *gdmHarness) aeCount() int { return len(h.cam.aeFrames) }

func aeValue(t *testing.T, d []byte) string {
	t.Helper()
	end := 50 + int(d[39]) + 1
	return string(d[end : end+int(gdmU16(d[40:42]))])
}

var bg = context.Background()

// ---------------------------------------------------------------------
// get
// ---------------------------------------------------------------------

func TestGDMControlGet(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.nvm = 0x0200 // pan auto, fixed on
	r := h.run(bg, ControlRequest{Op: OpGet, Lens: LensBoth}, nil)
	if r.Err != "" || r.Raw != 512 || r.BeforeRaw != -1 || r.Accepted != "" {
		t.Fatalf("%+v", r)
	}
	if fmt.Sprint(h.cam.sent) != "[50/b7 32/b8]" || h.aeCount() != 0 {
		t.Fatalf("sent %v", h.cam.sent)
	}
	if h.unclaimed != 0 {
		t.Fatalf("%d replies not claimed", h.unclaimed)
	}
}

func TestGDMControlGetFragmentedReply(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.nvm = 0x0101
	h.cam.fragB8 = true
	r := h.run(bg, ControlRequest{Op: OpGet, Lens: LensPan}, nil)
	if r.Err != "" || r.Raw != 257 {
		t.Fatalf("%+v", r)
	}
	if h.cam.fragAcks < 2 || h.unclaimed != 0 {
		t.Fatalf("frag acks %d unclaimed %d", h.cam.fragAcks, h.unclaimed)
	}
}

func TestGDMControlGetReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		set    func(*gdmFakeCam)
		detail string
	}{
		{"silent", func(c *gdmFakeCam) { c.silentB7 = true }, "no-b7-ack"},
		{"no-b8", func(c *gdmFakeCam) { c.silentB8 = true }, "no-reply"},
		{"ack-code", func(c *gdmFakeCam) { c.b7AckCode = 0xc }, "b7-ack-code"},
		{"reply-err", func(c *gdmFakeCam) { c.b8Err = 0x1f6f }, "reply-err"},
		{"bad-json", func(c *gdmFakeCam) { c.jsonBody = `{"ProWritable":` }, "reply-decode"},
		{"missing", func(c *gdmFakeCam) { c.jsonBody = `{"ProWritable":{"light":{}}}` }, "value-missing"},
		{"invalid", func(c *gdmFakeCam) { c.nvm = 0x0303 }, "value-invalid"},
		{"array", func(c *gdmFakeCam) {
			c.jsonBody = `{"ProWritable":{"videoSetting":{"setVal":{"nightViewMode":[0,2]}}}}`
		}, "value-invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newGDMHarness(t, nil)
			tc.set(h.cam)
			start := h.clk.now()
			r := h.run(bg, ControlRequest{Op: OpGet}, nil)
			if r.Err != "read-failed" || r.Detail != tc.detail || r.Raw != -1 || r.Accepted != "" {
				t.Fatalf("%+v", r)
			}
			if h.cam.b7Count != 1 {
				t.Fatalf("b7 count %d", h.cam.b7Count)
			}
			if tc.name == "silent" {
				if took := h.clk.now().Sub(start); took < gdmReadWait || took > gdmReadWait+time.Second {
					t.Fatalf("read wait %v", took)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------
// set
// ---------------------------------------------------------------------

func TestGDMControlSetBoth(t *testing.T) {
	h := newGDMHarness(t, nil)
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, nil)
	want := ControlResult{Raw: 514, BeforeRaw: 0, Target: 514, Accepted: "yes", Changed: true, Confirmed: true}
	if r != want {
		t.Fatalf("%+v", r)
	}
	if fmt.Sprint(h.cam.sent) != "[50/b7 32/b8 100/ae 32/af 50/b7 32/b8]" {
		t.Fatalf("sent %v", h.cam.sent)
	}
	ae := h.cam.aeFrames[0]
	if aeValue(t, ae) != "514" || gdmU64(ae[24:32]) != tGDMTermID || gdmU64(ae[42:50]) != tGDMDevID ||
		gdmU64(ae[4:12]) != tGDMRoutingID || gdmU32(ae[32:36]) == 0 {
		t.Fatal("0xAE fields")
	}
	// Sqnums strictly increase: b7, ae, b7.
	if gdmU32(ae[12:16]) != 102 {
		t.Fatalf("ae sqnum %d", gdmU32(ae[12:16]))
	}
}

func TestGDMControlSetOneLensPreservesOther(t *testing.T) {
	for _, tc := range []struct {
		lens         ControlLens
		mode         uint8
		before, want int64
	}{
		{LensPan, 1, 0x0200, 0x0201},   // fixed on kept, pan -> off
		{LensFixed, 0, 0x0102, 0x0002}, // pan on kept, fixed -> auto
		{LensPan, 2, 0x0102, 0x0102},   // no change, still one 0xAE
	} {
		h := newGDMHarness(t, nil)
		h.cam.nvm = tc.before
		r := h.run(bg, ControlRequest{Op: OpSet, Lens: tc.lens, Mode: tc.mode}, nil)
		if r.Err != "" || int64(r.Raw) != tc.want || int64(r.BeforeRaw) != tc.before || r.Changed != (tc.want != tc.before) || !r.Confirmed {
			t.Fatalf("%+v want %#x", r, tc.want)
		}
		if h.aeCount() != 1 || aeValue(t, h.cam.aeFrames[0]) != strconv.FormatInt(tc.want, 10) {
			t.Fatalf("ae count %d", h.aeCount())
		}
	}
}

func TestGDMControlSetStaleThenFresh(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.applyDelay = 10 * time.Second
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 1}, nil)
	if r.Err != "" || r.Raw != 257 || !r.Confirmed || r.Accepted != "yes" {
		t.Fatalf("%+v", r)
	}
	// read-first + re-reads at AF+3, +6, +9 (stale) and +12 (fresh).
	if h.cam.b7Count != 5 || h.aeCount() != 1 {
		t.Fatalf("b7=%d ae=%d", h.cam.b7Count, h.aeCount())
	}
}

func TestGDMControlSetUnconfirmed(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.applyDelay = time.Hour
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, nil)
	if r.Err != "unconfirmed" || r.Detail != "value-not-seen" || r.Accepted != "yes" || r.Raw != 0 || r.Target != 514 || r.Confirmed {
		t.Fatalf("%+v", r)
	}
	// Re-reads start at AF + 3, 6, 9, 12, 15; none after AF + 15.
	if h.cam.b7Count != 6 || h.aeCount() != 1 {
		t.Fatalf("b7=%d ae=%d", h.cam.b7Count, h.aeCount())
	}
}

func TestGDMControlSetRereadFailuresNotFatal(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.applyDelay = 5 * time.Second
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, func(int) {
		// After the write, the first re-read goes unanswered.
		h.cam.silentB7 = h.aeCount() == 1 && h.cam.b7Count == 1
	})
	if r.Err != "" || r.Raw != 514 {
		t.Fatalf("%+v", r)
	}
}

func TestGDMControlSetAFError(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.afErr = 7
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, nil)
	if r.Err != "af-error" || r.Detail != "af-err" || r.Code != 7 || r.Accepted != "no" || r.Raw != 0 {
		t.Fatalf("%+v", r)
	}
	if h.aeCount() != 1 || h.cam.b7Count != 1 {
		t.Fatalf("ae=%d b7=%d", h.aeCount(), h.cam.b7Count)
	}
	h2 := newGDMHarness(t, nil)
	h2.cam.afErr = gdmErrCodeOKJava
	if r := h2.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, nil); r.Err != "" {
		t.Fatalf("20000 must be success: %+v", r)
	}
}

func TestGDMControlSetRefusals(t *testing.T) {
	for _, tc := range []struct {
		name        string
		set         func(*gdmFakeCam)
		err, detail string
		accepted    string
		code        int
	}{
		{"ae-ack-code", func(c *gdmFakeCam) { c.aeAckCode = 4 }, "ack-code", "ae-ack", "no", 4},
		{"msg-id", func(c *gdmFakeCam) { c.afMsgXor = 0x55 }, "msg-id-mismatch", "af-msg-id", "unknown", 0},
		{"no-ack", func(c *gdmFakeCam) { c.silentAE = true }, "write-unanswered", "no-ae-ack", "unknown", 0},
		{"no-af", func(c *gdmFakeCam) { c.noAF = true }, "write-unanswered", "no-af", "unknown", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newGDMHarness(t, nil)
			tc.set(h.cam)
			r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, nil)
			if r.Err != tc.err || r.Detail != tc.detail || r.Accepted != tc.accepted || r.Code != tc.code || r.Raw != 0 {
				t.Fatalf("%+v", r)
			}
			// The 0xAE went out in every case, so its value is reported.
			if r.Target != 514 {
				t.Fatalf("target %d", r.Target)
			}
			if h.aeCount() != 1 {
				t.Fatalf("ae=%d (exactly one, never resent)", h.aeCount())
			}
		})
	}
}

func TestGDMControlSetWriteTimeoutIsSixSeconds(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.silentAE = true
	var aeAt time.Time
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, func(int) {
		if aeAt.IsZero() && h.aeCount() == 1 {
			aeAt = h.clk.now()
		}
	})
	if r.Detail != "no-ae-ack" {
		t.Fatalf("%+v", r)
	}
	if took := h.clk.now().Sub(aeAt); took < gdmAEReplyWait || took > gdmAEReplyWait+time.Second {
		t.Fatalf("waited %v", took)
	}
}

func TestGDMControlSetReadFirstFailureSendsNoAE(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.nvm = 0x0303
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensPan, Mode: 1}, nil)
	if r.Err != "read-failed" || r.Detail != "value-invalid" || r.Accepted != "no" || r.Target != -1 || h.aeCount() != 0 {
		t.Fatalf("%+v ae=%d", r, h.aeCount())
	}
}

// ---------------------------------------------------------------------
// guards
// ---------------------------------------------------------------------

func TestGDMControlFallbackDeviceRefused(t *testing.T) {
	for _, op := range []ControlOp{OpSet, OpGet} {
		h := newGDMHarness(t, func(e *gdmEnv) { e.exact = false })
		r := h.run(bg, ControlRequest{Op: op, Lens: LensBoth, Mode: 2}, nil)
		if r.Err != "device-not-exact" || r.Detail != "fallback-device" {
			t.Fatalf("%+v", r)
		}
		if op == OpSet && r.Accepted != "no" {
			t.Fatalf("%+v", r)
		}
		if len(h.cam.sent) != 0 {
			t.Fatalf("sent %v", h.cam.sent)
		}
	}
}

func TestGDMControlMissingIDs(t *testing.T) {
	for detail, edit := range map[string]func(*gdmEnv){
		"routing-id": func(e *gdmEnv) { e.routingID = 0 },
		"term-id":    func(e *gdmEnv) { e.termID = 0 },
		"device-id":  func(e *gdmEnv) { e.dstTID = 0 },
	} {
		h := newGDMHarness(t, edit)
		r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, nil)
		if r.Err != "missing-id" || r.Detail != detail || len(h.cam.sent) != 0 {
			t.Fatalf("%s: %+v sent %v", detail, r, h.cam.sent)
		}
	}
	// Fallback outranks a missing id.
	h := newGDMHarness(t, func(e *gdmEnv) { e.exact, e.dstTID = false, 0 })
	if r := h.run(bg, ControlRequest{Op: OpSet}, nil); r.Err != "device-not-exact" {
		t.Fatalf("%+v", r)
	}
}

func TestGDMControlInvalidRequest(t *testing.T) {
	h := newGDMHarness(t, nil)
	for _, req := range []ControlRequest{
		{Op: OpSet, Lens: LensBoth, Mode: 3},
		{Op: OpSet, Lens: ControlLens(7), Mode: 1},
		{Op: ControlOp(9)},
	} {
		r := h.run(bg, req, nil)
		if r.Err != "bad-request" {
			t.Fatalf("%+v -> %+v", req, r)
		}
	}
	if len(h.cam.sent) != 0 {
		t.Fatalf("sent %v", h.cam.sent)
	}
	for v, want := range map[int64]int64{0x0200: 0x0201, 0x0002: 0x0002} {
		if got := gdmTarget(v, LensPan, 1); v == 0x0200 && got != want {
			t.Fatalf("target %#x", got)
		}
	}
	if gdmTarget(0x0102, LensBoth, 0) != 0 || gdmTarget(0x0102, LensFixed, 2) != 0x0202 {
		t.Fatal("gdmTarget")
	}
}

// ---------------------------------------------------------------------
// session lifecycle, timeouts, serialisation, panics
// ---------------------------------------------------------------------

func TestGDMControlNotReady(t *testing.T) {
	var nilCtl *gdmControl
	if r := nilCtl.control(bg, ControlRequest{Op: OpGet}); r.Err != "not-streaming" || r.Detail != "connecting" {
		t.Fatalf("%+v", r)
	}
	c := newGDMControl(time.Now)
	if r := c.control(bg, ControlRequest{Op: OpSet}); r.Err != "not-streaming" || r.Detail != "connecting" || r.Accepted != "no" {
		t.Fatalf("%+v", r)
	}
	if nilCtl.usable() || c.usable() {
		t.Fatal("unarmed controller usable")
	}
	// tick/wants/onDatagram/shutdown on an unarmed or nil controller are no-ops.
	nilCtl.tick()
	nilCtl.shutdown()
	if nilCtl.wants(make([]byte, 64)) || c.wants(make([]byte, 64)) {
		t.Fatal("unarmed wants")
	}
	c.tick()
	c.onDatagram(make([]byte, 64))
}

func TestGDMControlSessionLostBeforeWrite(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.silentB7 = true
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, func(i int) {
		if i == 5 {
			h.c.shutdown()
		}
	})
	if r.Err != "session-lost" || r.Detail != "before-write" || r.Accepted != "no" || h.aeCount() != 0 {
		t.Fatalf("%+v", r)
	}
	if r := h.c.control(bg, ControlRequest{Op: OpGet}); r.Err != "session-lost" || r.Detail != "shutdown" {
		t.Fatalf("after shutdown: %+v", r)
	}
	if h.c.usable() {
		t.Fatal("usable after shutdown")
	}
	h.c.shutdown() // idempotent
}

func TestGDMControlSessionLostAfterWrite(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.silentAE = true
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, func(int) {
		if h.aeCount() == 1 {
			h.c.shutdown()
		}
	})
	if r.Err != "session-lost" || r.Detail != "after-write" || r.Accepted != "unknown" || r.Target != 514 {
		t.Fatalf("%+v", r)
	}
}

// The caller gives up after the 0xAE went out: giveUp reads job.target
// from the caller goroutine (ordered by the sentAE CAS; run with -race).
func TestGDMControlCallerTimeoutAfterWriteCarriesTarget(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.silentAE = true
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	r := h.run(ctx, ControlRequest{Op: OpSet, Lens: LensPan, Mode: 1}, func(int) {
		if h.aeCount() == 1 {
			cancel()
		}
	})
	if r.Err != "internal" || r.Detail != "timeout" || r.Accepted != "unknown" || r.Target != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestGDMControlPanicAfterWriteCarriesTarget(t *testing.T) {
	h := newGDMHarness(t, nil)
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, func(int) {
		if h.aeCount() == 1 {
			h.panicSend = true // the next send (the 0xAF ACK) panics
		}
	})
	if r.Err != "internal" || r.Detail != "panic" || r.Accepted != "unknown" || r.Target != 514 {
		t.Fatalf("%+v", r)
	}
}

func TestGDMControlSessionLostWhileQueued(t *testing.T) {
	h := newGDMHarness(t, nil)
	res := make(chan ControlResult, 1)
	go func() { res <- h.c.control(bg, ControlRequest{Op: OpGet}) }()
	for len(h.c.jobs) == 0 {
		runtime.Gosched()
	}
	h.c.shutdown() // never ticked: the job is still queued
	if r := <-res; r.Err != "session-lost" || r.Detail != "before-write" {
		t.Fatalf("%+v", r)
	}
	if len(h.cam.sent) != 0 {
		t.Fatalf("sent %v", h.cam.sent)
	}
}

func TestGDMControlCallerTimeoutBeforeWriteSendsNoAE(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.silentB7 = true
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	r := h.run(ctx, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, func(i int) {
		if i == 3 {
			cancel()
		}
	})
	if r.Err != "internal" || r.Detail != "timeout" || r.Accepted != "no" {
		t.Fatalf("%+v", r)
	}
	// Now let the camera answer: the abandoned job must never write.
	h.cam.silentB7 = false
	for i := 0; i < 200; i++ {
		h.step()
	}
	if h.aeCount() != 0 || len(h.c.active) != 0 {
		t.Fatalf("abandoned job wrote: ae=%d", h.aeCount())
	}
}

func TestGDMControlAbandonRaces(t *testing.T) {
	h := newGDMHarness(t, nil)
	// Abandoned while queued: start sends nothing.
	j := &gdmJob{req: ControlRequest{Op: OpSet, Mode: 2}, res: make(chan ControlResult, 1), lastValid: -1}
	j.st.Store(gdmJobAbandoned)
	h.c.jobs <- j
	h.step()
	if len(h.cam.sent) != 0 || len(h.c.active) != 0 {
		t.Fatalf("sent %v", h.cam.sent)
	}
	// Abandoned between the read and the write: write sends nothing.
	j = &gdmJob{req: ControlRequest{Op: OpSet, Mode: 2}, res: make(chan ControlResult, 1), lastValid: -1,
		hasDst: true, dst: tGDMDevID, exact: true}
	h.c.active = []*gdmJob{j}
	j.st.Store(gdmJobAbandoned)
	h.c.write(j, h.clk.now(), 0)
	if h.aeCount() != 0 || len(h.c.active) != 0 || len(j.res) != 0 {
		t.Fatal("abandoned write sent")
	}
	// Once sent, the caller cannot abandon: giveUp reports unknown.
	j = &gdmJob{req: ControlRequest{Op: OpSet, Mode: 2}, res: make(chan ControlResult, 1), lastValid: -1, target: 0x0202}
	j.st.Store(gdmJobSentAE)
	if r := h.c.giveUp(j, "internal", "timeout"); r.Accepted != "unknown" || r.Detail != "timeout" || r.Target != 0x0202 {
		t.Fatalf("%+v", r)
	}
}

// Concurrent requests are all admitted to the session at once; their
// reads are in flight together, and each gets its own reply.
func TestGDMControlConcurrentRequestsOverlapReads(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.cam.nvm = 0x0101
	const n = 4
	res := make(chan ControlResult, n)
	for i := 0; i < n; i++ {
		go func() { res <- h.c.control(bg, ControlRequest{Op: OpGet}) }()
	}
	got := 0
	real := time.Now().Add(10 * time.Second)
	maxReads, maxActive := 0, 0
	for got < n && time.Now().Before(real) {
		select {
		case r := <-res:
			if r.Err != "" || r.Raw != 257 {
				t.Fatalf("%+v", r)
			}
			got++
			continue
		default:
		}
		h.c.tick()
		maxReads = max(maxReads, h.c.readsInFlight())
		maxActive = max(maxActive, len(h.c.active))
		h.step()
		runtime.Gosched()
	}
	if got != n || h.cam.b7Count != n {
		t.Fatalf("got %d results, %d reads", got, h.cam.b7Count)
	}
	if maxReads < 2 || maxActive < 2 {
		t.Fatalf("max reads in flight %d, max jobs active %d (want >= 2 each)", maxReads, maxActive)
	}
}

func TestGDMControlPanicDisables(t *testing.T) {
	h := newGDMHarness(t, nil)
	h.panicSend = true
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, nil)
	if r.Err != "internal" || r.Detail != "panic" || r.Accepted != "no" {
		t.Fatalf("%+v", r)
	}
	if h.c.usable() {
		t.Fatal("usable after panic")
	}
	if r := h.c.control(bg, ControlRequest{Op: OpGet}); r.Err != "not-streaming" || r.Detail != "control-disabled" {
		t.Fatalf("%+v", r)
	}
	h.panicSend = false
	h.step() // tick keeps working (no re-panic) and claims nothing
	if h.c.wants(gdmBuildBitAck(gdmSubRead, tGDMRoutingID, 1, 0, h.cam.sk, h.cam.pk)) {
		t.Fatal("disabled controller claims datagrams")
	}
}

func TestGDMControlIdleTickIsCheap(t *testing.T) {
	h := newGDMHarness(t, nil)
	calls := 0
	h.c.now = func() time.Time { calls++; return h.clk.now() }
	allocs := testing.AllocsPerRun(100, h.c.tick)
	if allocs != 0 || calls != 0 {
		t.Fatalf("idle tick: %v allocs, %d clock reads", allocs, calls)
	}
}

// ---------------------------------------------------------------------
// wants: what the control loop claims
// ---------------------------------------------------------------------

func TestGDMWants(t *testing.T) {
	h := newGDMHarness(t, nil)
	sk, pk := h.cam.sk, h.cam.pk
	frame := func(proto, sub byte, flags uint32) []byte {
		b := make([]byte, 32)
		b[0], b[1] = proto, sub
		b[20], b[21], b[22], b[23] = byte(flags), byte(flags>>8), byte(flags>>16), byte(flags>>24)
		return b
	}
	frag := gdmBuildFragment(tGDMPeerID, 1, 40, 1, 0, false, make([]byte, 40), 1)
	for _, tc := range []struct {
		name string
		b    []byte
		want bool
	}{
		{"mtp", frame(0xC0, 0x00, 0), false},
		{"ca", frame(0x7E, 0xCA, 0), false},
		{"b9", frame(0x7E, 0xB9, 0), false},
		{"b7-request", frame(0x7E, 0xB7, 2<<16|3<<18), false},
		{"b7-ack", gdmBuildBitAck(0xB7, tGDMRoutingID, 1, 0, sk, pk), true},
		{"ae-ack", gdmBuildBitAck(0xAE, tGDMRoutingID, 1, 0, sk, pk), true},
		{"b8", frame(0x7E, 0xB8, gdmFlagResp), true},
		{"af", frame(0x7E, 0xAF, gdmFlagResp), true},
		{"af-plain", frame(0x7F, 0xAF, 0), true},
		{"short", make([]byte, 10), false},
		{"frag-idle", frag, false},
		{"frag-ack", frame(0x70, 0x02, 0), false},
	} {
		if got := h.c.wants(tc.b); got != tc.want {
			t.Errorf("%s: wants=%v", tc.name, got)
		}
	}
	// Fragments are claimed during a job and for 30 s after it.
	h.run(bg, ControlRequest{Op: OpGet}, nil)
	if !h.c.wants(frag) {
		t.Fatal("fragment not claimed right after a job")
	}
	h.clk.advance(gdmWindowLinger)
	if h.c.wants(frag) {
		t.Fatal("fragment claimed 30 s after the job")
	}
}

func TestGDMNoAFAckBeforeAnyAE(t *testing.T) {
	h := newGDMHarness(t, nil)
	af := gdmAFPlain(5, 1, 0)
	gdmEncryptRespMode2(af, h.cam.sk, h.cam.pk)
	h.c.onDatagram(af)
	if len(h.cam.sent) != 0 {
		t.Fatalf("ACKed an 0xAF with no 0xAE sent: %v", h.cam.sent)
	}
	// An unsolicited 0xB8 is ACKed (it is the protocol's reply), but
	// matched to nothing.
	b8 := gdmBuildB8Plain(5, []byte(`{}`))
	gdmEncryptRespMode2(b8, h.cam.sk, h.cam.pk)
	h.c.onDatagram(b8)
	if fmt.Sprint(h.cam.sent) != "[32/b8]" {
		t.Fatalf("sent %v", h.cam.sent)
	}
	// Wrong routing id: dropped, not ACKed.
	bad := gdmBuildB8Plain(5, []byte(`{}`))
	bad[4] ^= 1
	gdmEncryptRespMode2(bad, h.cam.sk, h.cam.pk)
	h.c.onDatagram(bad)
	if len(h.cam.sent) != 1 {
		t.Fatalf("sent %v", h.cam.sent)
	}
}

// ---------------------------------------------------------------------
// device selection
// ---------------------------------------------------------------------

func TestSelectTargetDevice(t *testing.T) {
	a := DeviceInfo{TID: 1, Name: "roof"}
	b := DeviceInfo{TID: 2, Name: "porch"}
	b2 := DeviceInfo{TID: 3, Name: "porch"}
	for _, tc := range []struct {
		devs  []DeviceInfo
		name  string
		tid   uint64
		exact bool
	}{
		{[]DeviceInfo{a, b}, "porch", 2, true},
		{[]DeviceInfo{a, b}, "roof", 1, true},
		{[]DeviceInfo{a, b}, "garden", 1, false}, // fallback to devices[0]
		{[]DeviceInfo{a, b}, "", 1, false},
		{[]DeviceInfo{a, b, b2}, "porch", 2, false}, // ambiguous: first match, not exact
		{nil, "roof", 0, false},
	} {
		d, exact := selectTargetDevice(tc.devs, tc.name)
		if d.TID != tc.tid || exact != tc.exact {
			t.Errorf("%q: tid=%d exact=%v", tc.name, d.TID, exact)
		}
	}
}

func TestGDMControlResultsCarryNoIDs(t *testing.T) {
	// Every result type above went through gdmCheckNoLeak in run(); this
	// also covers the struct's printed form for a full ok set.
	h := newGDMHarness(t, nil)
	r := h.run(bg, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, nil)
	s := fmt.Sprintf("%+v %#v", r, r)
	gdmCheckNoLeak(t, s)
	if strings.Contains(s, "{\"") {
		t.Fatal("JSON in result")
	}
}

// A set whose read-first finishes with too little of the caller's
// deadline left for the ACK/0xAF wait and a re-read sends no 0xAE.
func TestGDMControlSetInsufficientBudgetSendsNoAE(t *testing.T) {
	h := newGDMHarness(t, nil)
	ctx, cancel := context.WithTimeout(bg, gdmMinWriteBudget-time.Second)
	defer cancel()
	r := h.run(ctx, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, nil)
	if r.Err != "internal" || r.Detail != "timeout" || r.Accepted != "no" || r.Target != -1 {
		t.Fatalf("%+v", r)
	}
	if h.aeCount() != 0 {
		t.Fatalf("sent %d 0xAE", h.aeCount())
	}
	// With enough budget the same set writes once.
	h2 := newGDMHarness(t, nil)
	ctx2, cancel2 := context.WithTimeout(bg, gdmMinWriteBudget+30*time.Second)
	defer cancel2()
	if r := h2.run(ctx2, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, nil); r.Err != "" || h2.aeCount() != 1 {
		t.Fatalf("%+v ae=%d", r, h2.aeCount())
	}
}
