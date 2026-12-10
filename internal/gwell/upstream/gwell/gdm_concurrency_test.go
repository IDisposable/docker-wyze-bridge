package gwell

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------
// A fake Gwell server with several cameras behind one control session.
// Each camera answers frames addressed to its own device ID. Read
// replies are QuickLZ-framed and fragmented, and every fragment of every
// camera's reply carries the same peer ID. The fragment sqnum is the same
// within one reply and comes from one large counter for the whole
// session that rises by 1350-4548 between replies, as measured live; a
// test can pin a camera's fragment sqnum to force two replies under one
// key. By default every reply has the same length, so colliding replies
// also share orig_len and fragment count. The caller shuffles replies
// before delivering them, so ACKs, fragments and 0xAF replies of
// different cameras arrive interleaved and out of order; with dups set,
// fragments are also delivered twice, and with resend set, fragments of
// earlier replies are delivered again later.
// ---------------------------------------------------------------------

type gdmMultiDev struct {
	nvm, pending int64
	pendingAt    time.Time
	b7           int
	ae           []int64 // values the 0xAE frames carried

	silentB7 bool // no ACK, no 0xB8
	silentAE bool // no ACK, no 0xAF
	// ackOnlyB7: the 0xB7 is ACKed but its reply is kept in held instead
	// of being sent; a test delivers it late, or never.
	ackOnlyB7 bool
	held      []gdmMultiReply
	// fragSq, when nonzero, is the fragment sqnum of every reply of this
	// camera (a forced key collision).
	fragSq uint32
	// pad, when nonzero, sets the JSON padding (and so the reply length).
	pad int
}

type gdmMultiReply struct {
	data  []byte
	group int // >0: the last datagram of this group ends a read reply
}

type gdmMultiCam struct {
	t          *testing.T
	sk, pk     *RC5Key
	now        func() time.Time
	rng        *rand.Rand
	applyDelay time.Duration
	devs       map[uint64]*gdmMultiDev
	queue      []gdmMultiReply

	fragSq      uint32 // the session-wide fragment counter
	nextGroup   int
	groupLeft   map[int]int
	outstanding int // reads answered whose fragments are not all delivered
	maxOut      int

	dups   bool            // deliver some fragments twice
	resend bool            // deliver fragments of earlier replies again
	sentFr []gdmMultiReply // every fragment sent, for resend
	// replies records, per 0xB7 sqnum, the value its 0xB8 carried.
	replies map[uint32]int64
}

func newGDMMultiCam(t *testing.T, now func() time.Time, n int) *gdmMultiCam {
	sk, pk := gdmTestKeys()
	m := &gdmMultiCam{
		t: t, sk: sk, pk: pk, now: now, rng: rand.New(rand.NewSource(3)),
		devs: map[uint64]*gdmMultiDev{}, groupLeft: map[int]int{},
		fragSq: 263987140, replies: map[uint32]int64{},
	}
	for i := 0; i < n; i++ {
		m.devs[gdmMultiTID(i)] = &gdmMultiDev{nvm: gdmMultiValue(i), pending: -1}
	}
	return m
}

func gdmMultiTID(i int) uint64 { return 0x5100 + uint64(i) }

// gdmMultiValue is camera i's starting value: different for each of
// cameras 0-8 (pan i%3, fixed (i/3)%3).
func gdmMultiValue(i int) int64 { return int64(i%3) | int64((i/3)%3)<<8 }

func (d *gdmMultiDev) valueNow(now time.Time) int64 {
	if d.pending >= 0 && !now.Before(d.pendingAt) {
		d.nvm, d.pending = d.pending, -1
	}
	return d.nvm
}

func (m *gdmMultiCam) push(group int, b []byte) {
	m.queue = append(m.queue, gdmMultiReply{data: b, group: group})
	if group > 0 {
		m.groupLeft[group]++
	}
}

// delivered is called for each datagram as it is handed to the session.
func (m *gdmMultiCam) delivered(r gdmMultiReply) {
	if r.group == 0 {
		return
	}
	m.groupLeft[r.group]--
	if m.groupLeft[r.group] == 0 {
		delete(m.groupLeft, r.group)
		m.outstanding--
	}
}

// reply builds camera dst's fragmented 0xB8 for the 0xB7 with sqnum sq.
func (m *gdmMultiCam) reply(dev *gdmMultiDev, dst uint64, sq uint32) [][]byte {
	v := dev.valueNow(m.now())
	m.replies[sq] = v
	pad := dev.pad
	if pad == 0 {
		pad = 300
	}
	js, _ := json.Marshal(map[string]interface{}{"ProWritable": map[string]interface{}{
		"videoSetting": map[string]interface{}{"setVal": map[string]interface{}{
			"nightViewMode": v, "pad": strings.Repeat("y", pad-len(strconv.FormatInt(v, 10)))}}}})
	b8 := gdmBuildB8Plain(sq, js)
	binary.LittleEndian.PutUint64(b8[24:32], dst)
	b8 = gdmZipStored(b8)
	gdmEncryptRespMode2(b8, m.sk, m.pk)
	parts := gdmSplit(b8, 64)
	m.fragSq += uint32(1350 + m.rng.Intn(4548-1350+1))
	fsq := m.fragSq
	if dev.fragSq != 0 {
		fsq = dev.fragSq
	}
	out := make([][]byte, len(parts))
	for i, p := range parts {
		out[i] = gdmBuildFragment(tGDMPeerID, fsq, uint16(len(b8)), uint8(len(parts)), uint8(i), false, p, uint16(0x500+i))
	}
	return out
}

func (m *gdmMultiCam) onSend(b []byte) {
	if b[0] == gdmProtoFrag {
		return // fragment ACK
	}
	d := append([]byte(nil), b...)
	if !DecryptFrameMode2(d, m.sk, m.pk) {
		m.t.Errorf("controller frame sub %02x failed chkval", b[1])
		return
	}
	if gdmU32(d[20:24])&gdmFlagAck != 0 {
		return
	}
	sq := gdmU32(d[12:16])
	switch d[1] {
	case gdmSubRead:
		dst := gdmU64(d[24:32])
		dev := m.devs[dst]
		if dev == nil {
			m.t.Errorf("0xB7 for an unknown device")
			return
		}
		dev.b7++
		if dev.silentB7 {
			return
		}
		m.push(0, gdmBuildBitAck(gdmSubRead, tGDMRoutingID, sq, 0, m.sk, m.pk))
		frags := m.reply(dev, dst, sq)
		if dev.ackOnlyB7 {
			for _, f := range frags {
				dev.held = append(dev.held, gdmMultiReply{data: f})
			}
			return
		}
		m.nextGroup++
		g := m.nextGroup
		m.outstanding++
		m.maxOut = max(m.maxOut, m.outstanding)
		for _, f := range frags {
			m.push(g, f)
			if m.dups && m.rng.Intn(3) == 0 {
				m.push(0, f)
			}
			m.sentFr = append(m.sentFr, gdmMultiReply{data: f})
		}
		if m.resend && len(m.sentFr) > len(frags) {
			for k := 0; k < 3; k++ {
				m.push(0, m.sentFr[m.rng.Intn(len(m.sentFr)-len(frags))].data)
			}
		}
	case gdmSubWrite:
		dst := gdmU64(d[42:50])
		dev := m.devs[dst]
		if dev == nil {
			m.t.Errorf("0xAE for an unknown device")
			return
		}
		end := 50 + int(d[39]) + 1
		v, err := strconv.ParseInt(string(d[end:end+int(gdmU16(d[40:42]))]), 10, 64)
		if err != nil {
			m.t.Errorf("value text: %v", err)
		}
		dev.ae = append(dev.ae, v)
		if dev.silentAE {
			return
		}
		m.push(0, gdmBuildBitAck(gdmSubWrite, tGDMRoutingID, sq, 0, m.sk, m.pk))
		af := gdmAFPlain(sq, gdmU32(d[32:36]), 0)
		binary.LittleEndian.PutUint64(af[32:40], dst)
		binary.LittleEndian.PutUint64(af[40:48], dst)
		gdmEncryptRespMode2(af, m.sk, m.pk)
		m.push(0, af)
		dev.pending, dev.pendingAt = v, m.now().Add(m.applyDelay)
	}
}

// take removes everything queued, shuffled.
func (m *gdmMultiCam) take(rng *rand.Rand) []gdmMultiReply {
	q := m.queue
	m.queue = nil
	rng.Shuffle(len(q), func(i, j int) { q[i], q[j] = q[j], q[i] })
	return q
}

// readsInFlight counts the active jobs with a 0xB7 out.
func (c *gdmControl) readsInFlight() int {
	n := 0
	for _, j := range c.active {
		if j.rd.active {
			n++
		}
	}
	return n
}

// gdmMultiJob queues one job for camera i on c from a new goroutine.
func gdmMultiJob(ctx context.Context, c *gdmControl, i int, req ControlRequest, res chan<- [2]interface{}) {
	go func() {
		r := c.controlJob(ctx, req, func(j *gdmJob) { j.hasDst, j.dst, j.exact = true, gdmMultiTID(i), true })
		res <- [2]interface{}{i, r}
	}()
}

// gdmMultiHarness plays the session goroutine on a fake clock.
type gdmMultiHarness struct {
	t         *testing.T
	c         *gdmControl
	m         *gdmMultiCam
	clk       *gdmTestClock
	rng       *rand.Rand
	sq        uint32
	panicSend bool
	maxActive int
	maxReads  int // most 0xB7 reads in flight at once, seen by the session
}

func newGDMMultiHarness(t *testing.T, n int) *gdmMultiHarness {
	clk := &gdmTestClock{t: time.Unix(2_000_000, 0)}
	h := &gdmMultiHarness{t: t, clk: clk, rng: rand.New(rand.NewSource(7)), sq: 100}
	h.m = newGDMMultiCam(t, clk.now, n)
	h.c = newGDMControl(clk.now)
	h.c.arm(gdmEnv{
		send: func(b []byte) {
			if h.panicSend {
				panic("send blew up")
			}
			h.m.onSend(b)
		},
		nextSqnum: func() uint32 { h.sq++; return h.sq },
		sessKey:   h.m.sk, pwdKey: h.m.pk,
		routingID: tGDMRoutingID, termID: tGDMTermID,
	})
	return h
}

// deliver hands one datagram to the session as the read loop would.
func (h *gdmMultiHarness) deliver(r gdmMultiReply) {
	h.m.delivered(r)
	if h.c.wants(r.data) {
		h.c.onDatagram(r.data)
	}
	h.observe()
}

// step is one read-loop pass: tick, then every queued reply in random
// order, then 100 ms of fake time.
func (h *gdmMultiHarness) step() {
	h.c.tick()
	h.observe()
	for _, r := range h.m.take(h.rng) {
		h.deliver(r)
	}
	h.clk.advance(100 * time.Millisecond)
}

func (h *gdmMultiHarness) observe() {
	h.maxActive = max(h.maxActive, len(h.c.active))
	h.maxReads = max(h.maxReads, h.c.readsInFlight())
}

// waitQueued waits (real time) until n jobs sit in the session's queue.
func (h *gdmMultiHarness) waitQueued(n int) {
	real := time.Now().Add(5 * time.Second)
	for len(h.c.jobs) < n {
		if time.Now().After(real) {
			h.t.Fatalf("only %d of %d jobs queued", len(h.c.jobs), n)
		}
		runtime.Gosched()
	}
}

// collect plays the session until n results arrived (or fake time ends).
func (h *gdmMultiHarness) collect(res <-chan [2]interface{}, n int, limit time.Duration) map[int]ControlResult {
	out := map[int]ControlResult{}
	start := h.clk.now()
	for len(out) < n {
		select {
		case v := <-res:
			out[v[0].(int)] = v[1].(ControlResult)
			continue
		default:
		}
		if h.clk.now().Sub(start) > limit {
			h.t.Fatalf("only %d of %d results after %v of fake time", len(out), n, limit)
		}
		if len(h.c.active) == 0 && len(h.c.jobs) == 0 {
			// The session has answered every job; wait (real time) for the
			// callers to hand the results over instead of running the
			// fake clock on.
			select {
			case v := <-res:
				out[v[0].(int)] = v[1].(ControlResult)
				continue
			case <-time.After(5 * time.Second):
				h.t.Fatalf("only %d of %d results; the session has none left", len(out), n)
			}
		}
		h.step()
		runtime.Gosched()
	}
	return out
}

// stepUntil steps the harness until cond holds (fake time limit 20 s).
func (h *gdmMultiHarness) stepUntil(what string, cond func() bool) {
	h.t.Helper()
	start := h.clk.now()
	for !cond() {
		if h.clk.now().Sub(start) > 20*time.Second {
			h.t.Fatalf("never: %s", what)
		}
		h.step()
		runtime.Gosched()
	}
}

// Six cameras set and three more get, all at once on one session, with
// every reply fragmented, zipped, shuffled across cameras, partly
// duplicated, and with fragments of earlier replies delivered again
// later. Every request gets its own camera's value: each get its own
// starting value, each set its own value as the one it read first, and
// exactly one 0xAE carrying its own target. Reads overlap, and the
// whole batch takes about as long as one set.
func TestGDMControlParallelReadsAndSetsManyCameras(t *testing.T) {
	const sets, gets = 6, 3
	const n = sets + gets
	h := newGDMMultiHarness(t, n)
	h.m.applyDelay = 10 * time.Second // the live read lag
	h.m.dups, h.m.resend = true, true
	res := make(chan [2]interface{}, n*4)
	lensOf := func(i int) ControlLens { return []ControlLens{LensBoth, LensPan, LensFixed}[i%3] }
	for i := 0; i < sets; i++ {
		gdmMultiJob(bg, h.c, i, ControlRequest{Op: OpSet, Lens: lensOf(i), Mode: uint8((i + 1) % 3)}, res)
	}
	for i := sets; i < n; i++ {
		gdmMultiJob(bg, h.c, i, ControlRequest{Op: OpGet}, res)
	}
	h.waitQueued(n)
	start := h.clk.now()
	out := h.collect(res, n, 60*time.Second)
	took := h.clk.now().Sub(start)
	for i := 0; i < sets; i++ {
		r := out[i]
		dev := h.m.devs[gdmMultiTID(i)]
		before := gdmMultiValue(i)
		want := gdmTarget(before, lensOf(i), uint8((i+1)%3))
		if r.Err != "" || !r.Confirmed || int64(r.Raw) != want || int64(r.Target) != want || int64(r.BeforeRaw) != before {
			t.Fatalf("camera %d: %+v (want before %d, target %d)", i, r, before, want)
		}
		if len(dev.ae) != 1 || dev.ae[0] != want {
			t.Fatalf("camera %d: 0xAE values %v, want exactly [%d]", i, dev.ae, want)
		}
		gdmCheckNoLeak(t, fmt.Sprintf("%+v", r))
	}
	for i := sets; i < n; i++ {
		if r := out[i]; r.Err != "" || int64(r.Raw) != gdmMultiValue(i) {
			t.Fatalf("camera %d get: %+v (want %d)", i, r, gdmMultiValue(i))
		}
	}
	if h.maxActive < n {
		t.Fatalf("jobs did not overlap: max active %d", h.maxActive)
	}
	if h.maxReads < n || h.m.maxOut < 2 {
		t.Fatalf("reads did not overlap: max in flight %d (session), %d (wire)", h.maxReads, h.m.maxOut)
	}
	// One set: read, write, 10 s lag seen by the 3 s-spaced re-reads.
	if took > 16*time.Second {
		t.Fatalf("%d parallel jobs took %v of fake time: they ran one after another", n, took)
	}
}

// More jobs than MaxControlJobs: the extra ones wait in the queue and run
// as slots free up; none is lost.
func TestGDMControlJobCapQueues(t *testing.T) {
	n := MaxControlJobs + 4
	h := newGDMMultiHarness(t, n)
	res := make(chan [2]interface{}, n)
	for i := 0; i < MaxControlJobs; i++ {
		gdmMultiJob(bg, h.c, i, ControlRequest{Op: OpGet, Lens: LensBoth}, res)
	}
	h.waitQueued(MaxControlJobs) // the queue holds MaxControlJobs
	for i := MaxControlJobs; i < n; i++ {
		gdmMultiJob(bg, h.c, i, ControlRequest{Op: OpGet, Lens: LensBoth}, res)
	}
	out := h.collect(res, n, 30*time.Second)
	for i := 0; i < n; i++ {
		if r := out[i]; r.Err != "" || int64(r.Raw) != gdmMultiValue(i) {
			t.Fatalf("camera %d: %+v", i, r)
		}
	}
	if h.maxActive > MaxControlJobs || h.maxReads > MaxControlJobs {
		t.Fatalf("%d jobs, %d reads active at once, cap %d", h.maxActive, h.maxReads, MaxControlJobs)
	}
}

// The session is superseded: no camera's 0xB7 is ACKed. Every camera's
// read is in flight at once, so all of them fail no-b7-ack together,
// within one read wait, not one wait each, and no 0xAE goes out.
func TestGDMControlSupersededReadsFailTogether(t *testing.T) {
	const n = 6
	h := newGDMMultiHarness(t, n)
	for i := 0; i < n; i++ {
		h.m.devs[gdmMultiTID(i)].silentB7 = true
	}
	res := make(chan [2]interface{}, n)
	gdmMultiJob(bg, h.c, 0, ControlRequest{Op: OpGet, Lens: LensBoth}, res)
	for i := 1; i < n; i++ {
		gdmMultiJob(bg, h.c, i, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, res)
	}
	h.waitQueued(n)
	start := h.clk.now()
	out := h.collect(res, n, 30*time.Second)
	if took := h.clk.now().Sub(start); took > gdmReadWait+time.Second {
		t.Fatalf("%d reads took %v of fake time: they timed out one after another", n, took)
	}
	if h.maxReads != n {
		t.Fatalf("at most %d reads in flight, want %d", h.maxReads, n)
	}
	for i := 0; i < n; i++ {
		r := out[i]
		if r.Err != "read-failed" || r.Detail != "no-b7-ack" || r.Raw != -1 {
			t.Fatalf("camera %d: %+v", i, r)
		}
		if i > 0 && r.Accepted != "no" {
			t.Fatalf("camera %d: %+v", i, r)
		}
		if d := h.m.devs[gdmMultiTID(i)]; d.b7 != 1 || len(d.ae) != 0 {
			t.Fatalf("camera %d: %d 0xB7, %d 0xAE", i, d.b7, len(d.ae))
		}
	}
}

// One camera's read is ACKed but never answered while other cameras'
// reads run beside it. Only that read ends no-reply; the others get their
// own values meanwhile. Its retry on the same session then gets its own
// value, even with its first reply arriving late, whole, before the
// retry's reply.
func TestGDMControlUnansweredReadDoesNotHoldOthers(t *testing.T) {
	const n = 4
	h := newGDMMultiHarness(t, n)
	d0 := h.m.devs[gdmMultiTID(0)]
	d0.nvm, d0.ackOnlyB7 = 0x0202, true
	res := make(chan [2]interface{}, n)
	for i := 0; i < n; i++ {
		gdmMultiJob(bg, h.c, i, ControlRequest{Op: OpGet, Lens: LensBoth}, res)
	}
	h.waitQueued(n)
	start := h.clk.now()
	others := map[int]ControlResult{}
	for len(others) < n-1 {
		select {
		case v := <-res:
			others[v[0].(int)] = v[1].(ControlResult)
			continue
		default:
		}
		if h.clk.now().Sub(start) > 2*time.Second {
			t.Fatalf("the other cameras waited for the unanswered read: %d of %d after %v", len(others), n-1, h.clk.now().Sub(start))
		}
		h.step()
		runtime.Gosched()
	}
	for i := 1; i < n; i++ {
		if r := others[i]; r.Err != "" || int64(r.Raw) != gdmMultiValue(i) {
			t.Fatalf("camera %d: %+v", i, r)
		}
	}
	if r := h.collect(res, 1, 10*time.Second)[0]; r.Err != "read-failed" || r.Detail != "no-reply" {
		t.Fatalf("silent camera: %+v", r)
	}

	// Camera 0 retries on the same session; its first read's reply comes
	// in late and whole, ahead of the retry's own reply.
	late := d0.held
	d0.held, d0.ackOnlyB7 = nil, false
	gdmMultiJob(bg, h.c, 0, ControlRequest{Op: OpGet, Lens: LensBoth}, res)
	h.waitQueued(1)
	h.c.tick() // the retry's 0xB7 goes out
	h.m.queue = append(append([]gdmMultiReply(nil), late...), h.m.queue...)
	if r := h.collect(res, 1, 20*time.Second)[0]; r.Err != "" || r.Raw != 0x0202 {
		t.Fatalf("camera 0's same-session retry: %+v", r)
	}
	if d0.b7 != 2 {
		t.Fatalf("camera 0: %d 0xB7, want 2 (read and retry)", d0.b7)
	}
}

// A read whose caller gave up while it was in flight ends without its
// reply. Its reply then arrives late and whole, interleaved with another
// camera's reply that is in flight: it matches no job and is dropped, and
// the other camera gets its own value. The same holds for a second copy
// of a reply whose read already finished, delivered unfragmented.
func TestGDMControlLateReplyNeverReachesAnotherCamera(t *testing.T) {
	h := newGDMMultiHarness(t, 2)
	d0, d1 := h.m.devs[gdmMultiTID(0)], h.m.devs[gdmMultiTID(1)]
	d0.nvm, d1.nvm = 0x0202, 0x0101
	res := make(chan [2]interface{}, 2)
	ctx0, cancel0 := context.WithCancel(bg)
	gdmMultiJob(ctx0, h.c, 0, ControlRequest{Op: OpGet, Lens: LensBoth}, res)
	h.waitQueued(1)
	h.c.tick() // camera 0's 0xB7 goes out
	held := h.m.queue
	h.m.queue = nil
	cancel0()
	if v := <-res; v[1].(ControlResult).Err != "internal" {
		t.Fatalf("abandoned: %+v", v[1])
	}
	gdmMultiJob(bg, h.c, 1, ControlRequest{Op: OpSet, Lens: LensPan, Mode: 0}, res)
	h.waitQueued(1)
	h.c.tick() // camera 0's job is dropped; camera 1's 0xB7 goes out
	cam1 := h.m.queue
	h.m.queue = nil
	if len(cam1) < 3 {
		t.Fatalf("camera 1's read: %d datagrams", len(cam1))
	}
	// Camera 1's ACK and first fragment, then camera 0's late reply, then
	// the rest of camera 1's.
	var order []gdmMultiReply
	order = append(order, cam1[:2]...)
	order = append(order, held...)
	order = append(order, cam1[2:]...)
	for _, r := range order {
		h.deliver(r)
	}
	r := h.collect(res, 1, 20*time.Second)[1]
	if r.Err != "" || r.BeforeRaw != 0x0101 || r.Raw != 0x0100 || len(d1.ae) != 1 || d1.ae[0] != 0x0100 {
		t.Fatalf("camera 1: %+v, 0xAE %v", r, d1.ae)
	}

	// Camera 0 reads and is answered; a second copy of that reply, whole
	// and unfragmented, arrives during camera 1's next read.
	gdmMultiJob(bg, h.c, 0, ControlRequest{Op: OpGet, Lens: LensBoth}, res)
	h.waitQueued(1)
	h.c.tick()
	var sq0 uint32
	for sq, v := range h.m.replies {
		if v == 0x0202 && sq > sq0 {
			sq0 = sq
		}
	}
	if r := h.collect(res, 1, 20*time.Second)[0]; r.Err != "" || r.Raw != 0x0202 {
		t.Fatalf("camera 0 on the same session: %+v", r)
	}
	copy0 := gdmBuildB8Plain(sq0, []byte(`{"ProWritable":{"videoSetting":{"setVal":{"nightViewMode":514}}}}`))
	gdmEncryptRespMode2(copy0, h.m.sk, h.m.pk)
	gdmMultiJob(bg, h.c, 1, ControlRequest{Op: OpGet, Lens: LensBoth}, res)
	h.waitQueued(1)
	h.c.tick() // camera 1's 0xB7 goes out
	h.deliver(gdmMultiReply{data: copy0})
	if len(h.c.active) != 1 || !h.c.active[0].rd.active {
		t.Fatal("the stale reply ended camera 1's read")
	}
	if r := h.collect(res, 1, 20*time.Second)[1]; r.Err != "" || r.Raw != 0x0100 {
		t.Fatalf("camera 1 after the stale reply: %+v", r)
	}
}

// A set re-reading to confirm gets a late copy of its first re-read's
// reply, claiming the target, while its next re-read is in flight: it
// names the earlier 0xB7, so it is dropped (the set does not confirm on
// it), and the in-flight re-read still waits for its own reply.
func TestGDMControlLateReplyOfEarlierReReadIgnored(t *testing.T) {
	h := newGDMMultiHarness(t, 1)
	h.m.applyDelay = 9 * time.Second
	d := h.m.devs[gdmMultiTID(0)]
	res := make(chan [2]interface{}, 1)
	gdmMultiJob(bg, h.c, 0, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}, res)
	h.waitQueued(1)
	h.stepUntil("the first re-read answered", func() bool { return d.b7 >= 2 })
	var first uint32
	for sq := range h.m.replies {
		first = max(first, sq)
	}
	d.ackOnlyB7 = true
	h.stepUntil("the second re-read out", func() bool { return d.b7 >= 3 })
	if len(h.c.active) != 1 || !h.c.active[0].rd.active {
		t.Fatal("setup: no re-read in flight")
	}
	j := h.c.active[0]
	inFlight := j.rd.sq
	stale := gdmBuildB8Plain(first, []byte(`{"ProWritable":{"videoSetting":{"setVal":{"nightViewMode":514}}}}`))
	gdmEncryptRespMode2(stale, h.m.sk, h.m.pk)
	h.deliver(gdmMultiReply{data: stale})
	if len(h.c.active) != 1 || !j.rd.active || j.rd.sq != inFlight {
		t.Fatal("a late reply to an earlier re-read ended the re-read in flight")
	}
	d.ackOnlyB7 = false
	h.m.queue = append(h.m.queue, d.held...)
	d.held = nil
	if r := h.collect(res, 1, 30*time.Second)[0]; r.Err != "" || !r.Confirmed || r.Raw != 0x0202 {
		t.Fatalf("%+v", r)
	}
	if len(d.ae) != 1 {
		t.Fatalf("%d 0xAE", len(d.ae))
	}
}

// Two cameras' replies are forced under one fragment key (same peer ID,
// same fragment sqnum), with the fragments interleaved. The reassembler
// discards the set as soon as the fragments disagree, so neither read
// gets the other camera's value: both end no-reply, and a retry of each,
// with distinct keys, gets its own value. Run with replies of the same
// length (they disagree on a fragment's bytes) and of different lengths
// (they disagree on orig_len).
func TestGDMControlFragmentKeyCollision(t *testing.T) {
	for _, sameLen := range []bool{true, false} {
		t.Run(fmt.Sprintf("same-length=%v", sameLen), func(t *testing.T) {
			h := newGDMMultiHarness(t, 2)
			d0, d1 := h.m.devs[gdmMultiTID(0)], h.m.devs[gdmMultiTID(1)]
			d0.nvm, d1.nvm = 0x0202, 0x0101
			d0.fragSq, d1.fragSq = 777, 777
			if !sameLen {
				d1.pad = 420
			}
			res := make(chan [2]interface{}, 2)
			for i := 0; i < 2; i++ {
				gdmMultiJob(bg, h.c, i, ControlRequest{Op: OpGet, Lens: LensBoth}, res)
			}
			h.waitQueued(2)
			h.c.tick() // both 0xB7 go out
			var acks, f0, f1 []gdmMultiReply
			for _, r := range h.m.queue {
				switch {
				case r.data[0] != gdmProtoFrag:
					acks = append(acks, r)
				case len(f0) < h.m.groupLeft[1]:
					f0 = append(f0, r)
				default:
					f1 = append(f1, r)
				}
			}
			h.m.queue = nil
			for _, r := range acks {
				h.deliver(r)
			}
			// Interleave the two replies' fragments index by index, the
			// first reply first at index 0 and the second first after that,
			// so that joining them would mix the two.
			for i := 0; i < max(len(f0), len(f1)); i++ {
				pair := []([]gdmMultiReply){f0, f1}
				if i > 0 {
					pair[0], pair[1] = f1, f0
				}
				for _, f := range pair {
					if i < len(f) {
						h.deliver(f[i])
					}
				}
			}
			if d, ok := h.c.reasm.done[gdmFragKey{tGDMPeerID, 777}]; !ok || !d.discarded {
				t.Fatal("the colliding set was not discarded")
			}
			out := h.collect(res, 2, 20*time.Second)
			for i := 0; i < 2; i++ {
				if r := out[i]; r.Err != "read-failed" || r.Detail != "no-reply" || r.Raw != -1 {
					t.Fatalf("camera %d: %+v", i, r)
				}
			}
			d0.fragSq, d1.fragSq = 0, 0
			for i := 0; i < 2; i++ {
				gdmMultiJob(bg, h.c, i, ControlRequest{Op: OpGet, Lens: LensBoth}, res)
			}
			h.waitQueued(2)
			out = h.collect(res, 2, 20*time.Second)
			if out[0].Err != "" || out[0].Raw != 0x0202 || out[1].Err != "" || out[1].Raw != 0x0101 {
				t.Fatalf("retries: %+v, %+v", out[0], out[1])
			}
		})
	}
}

// The session ends with several jobs in flight: each gets session-lost,
// with before-write / accepted "no" unless its own 0xAE went out
// (after-write, accepted "unknown", with its target). Covers jobs whose
// reads are in flight beside jobs waiting on their 0xAE.
func TestGDMControlShutdownAnswersEveryActiveJob(t *testing.T) {
	h := newGDMMultiHarness(t, 4)
	h.m.devs[gdmMultiTID(1)].silentAE = true // set, stuck after its 0xAE
	h.m.devs[gdmMultiTID(3)].silentAE = true // set, stuck after its 0xAE
	h.m.devs[gdmMultiTID(2)].silentB7 = true // set, stuck in its read
	h.m.devs[gdmMultiTID(0)].silentB7 = true // get, stuck in its read
	res := make(chan [2]interface{}, 4)
	set := ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 2}
	gdmMultiJob(bg, h.c, 1, set, res)
	gdmMultiJob(bg, h.c, 3, set, res)
	h.waitQueued(2)
	h.stepUntil("both 0xAE sent", func() bool {
		return len(h.m.devs[gdmMultiTID(1)].ae) == 1 && len(h.m.devs[gdmMultiTID(3)].ae) == 1
	})
	gdmMultiJob(bg, h.c, 2, set, res)
	gdmMultiJob(bg, h.c, 0, ControlRequest{Op: OpGet}, res)
	h.waitQueued(2)
	h.step()
	if len(h.c.active) != 4 || h.c.readsInFlight() != 2 {
		t.Fatalf("setup: %d active, %d reads in flight", len(h.c.active), h.c.readsInFlight())
	}
	h.c.shutdown()
	out := h.collect(res, 4, time.Second)
	if r := out[0]; r.Err != "session-lost" || r.Detail != "before-write" || r.Accepted != "" {
		t.Fatalf("get in its read: %+v", r)
	}
	if r := out[2]; r.Err != "session-lost" || r.Detail != "before-write" || r.Accepted != "no" || r.Target != -1 {
		t.Fatalf("set before write: %+v", r)
	}
	for _, i := range []int{1, 3} {
		before := gdmMultiValue(i)
		if r := out[i]; r.Err != "session-lost" || r.Detail != "after-write" || r.Accepted != "unknown" ||
			r.Target != 0x0202 || int64(r.BeforeRaw) != before {
			t.Fatalf("set %d after write: %+v", i, r)
		}
		if n := len(h.m.devs[gdmMultiTID(i)].ae); n != 1 {
			t.Fatalf("set %d: %d 0xAE", i, n)
		}
	}
	if len(h.m.devs[gdmMultiTID(2)].ae) != 0 {
		t.Fatal("a job sent past its step")
	}
}

// A panic with several jobs in flight fails all of them; a set whose
// 0xAE went out says so.
func TestGDMControlPanicAnswersEveryActiveJob(t *testing.T) {
	h := newGDMMultiHarness(t, 3)
	h.m.devs[gdmMultiTID(1)].silentAE = true
	h.m.devs[gdmMultiTID(0)].silentB7 = true
	res := make(chan [2]interface{}, 3)
	gdmMultiJob(bg, h.c, 1, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 1}, res)
	h.waitQueued(1)
	h.stepUntil("camera 1's 0xAE", func() bool { return len(h.m.devs[gdmMultiTID(1)].ae) == 1 })
	gdmMultiJob(bg, h.c, 0, ControlRequest{Op: OpGet}, res)
	h.waitQueued(1)
	h.stepUntil("camera 0's read", func() bool { return h.m.devs[gdmMultiTID(0)].b7 == 1 })
	h.m.devs[gdmMultiTID(2)].silentB7 = true
	gdmMultiJob(bg, h.c, 2, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: 1}, res)
	h.waitQueued(1)
	h.step()
	if len(h.c.active) != 3 {
		t.Fatalf("setup: %d active", len(h.c.active))
	}
	// The next send panics: a fragment arrives and is ACKed.
	h.panicSend = true
	h.m.queue = append(h.m.queue, gdmMultiReply{data: gdmBuildFragment(tGDMPeerID, 1, 40, 2, 0, false, make([]byte, 20), 1)})
	out := h.collect(res, 3, 2*time.Second)
	if h.c.usable() {
		t.Fatal("usable after a panic")
	}
	for i, r := range out {
		if r.Err != "internal" || r.Detail != "panic" {
			t.Fatalf("job %d: %+v", i, r)
		}
	}
	if r := out[0]; r.Accepted != "" {
		t.Fatalf("get: %+v", r)
	}
	if r := out[1]; r.Accepted != "unknown" || r.Target != 0x0101 {
		t.Fatalf("set after write: %+v", r)
	}
	if r := out[2]; r.Accepted != "no" || r.Target != -1 {
		t.Fatalf("set before write: %+v", r)
	}
}

// ---------------------------------------------------------------------
// The same server behind a real control session (read-loop goroutine,
// callers on their own goroutines), for the race detector.
// ---------------------------------------------------------------------

type gdmMultiConn struct {
	mu     sync.Mutex
	m      *gdmMultiCam
	rng    *rand.Rand
	in     chan []byte
	closed chan struct{}
	once   sync.Once
	rdl    time.Time
}

func newGDMMultiConn(t *testing.T, n int) *gdmMultiConn {
	c := &gdmMultiConn{
		m:      newGDMMultiCam(t, time.Now, n),
		rng:    rand.New(rand.NewSource(11)),
		in:     make(chan []byte, 4096),
		closed: make(chan struct{}),
	}
	go c.deliver()
	return c
}

// deliver hands queued replies to Read every millisecond, shuffled.
func (c *gdmMultiConn) deliver() {
	tk := time.NewTicker(time.Millisecond)
	defer tk.Stop()
	for {
		select {
		case <-c.closed:
			return
		case <-tk.C:
		}
		c.mu.Lock()
		q := c.m.take(c.rng)
		for _, r := range q {
			c.m.delivered(r)
		}
		c.mu.Unlock()
		for _, r := range q {
			select {
			case c.in <- r.data:
			case <-c.closed:
				return
			}
		}
	}
}

func (c *gdmMultiConn) Read(b []byte) (int, error) {
	c.mu.Lock()
	dl := c.rdl
	c.mu.Unlock()
	t := time.NewTimer(time.Until(dl))
	defer t.Stop()
	select {
	case d := <-c.in:
		return copy(b, d), nil
	case <-c.closed:
		return 0, net.ErrClosed
	case <-t.C:
		return 0, os.ErrDeadlineExceeded
	}
}

func (c *gdmMultiConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m.onSend(b)
	return len(b), nil
}

func (c *gdmMultiConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *gdmMultiConn) LocalAddr() net.Addr                { return &net.UDPAddr{} }
func (c *gdmMultiConn) RemoteAddr() net.Addr               { return &net.UDPAddr{} }
func (c *gdmMultiConn) SetDeadline(t time.Time) error      { return c.SetReadDeadline(t) }
func (c *gdmMultiConn) SetWriteDeadline(t time.Time) error { return nil }
func (c *gdmMultiConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.rdl = t
	c.mu.Unlock()
	return nil
}

// Several cameras each run get, set (write only, as the broker does) and
// get at once on one real session, with fragmented replies (some
// duplicated, some resent later) delivered out of order and reads
// overlapping. Run under -race.
func TestControlSessionConcurrentCamerasRace(t *testing.T) {
	const n = 6
	conn := newGDMMultiConn(t, n)
	conn.m.dups, conn.m.resend = true, true
	var sq uint32 = 100
	var devices []DeviceInfo
	for i := 0; i < n; i++ {
		devices = append(devices, DeviceInfo{TID: gdmMultiTID(i), Name: fmt.Sprintf("cam%d", i)})
	}
	env := gdmEnv{
		send:      func(b []byte) { _, _ = conn.Write(b) },
		nextSqnum: func() uint32 { sq++; return sq },
		sessKey:   conn.m.sk, pwdKey: conn.m.pk,
		routingID: tGDMRoutingID, termID: tGDMTermID,
	}
	// startControlSession, with this fake's environment.
	cs := &ControlSession{conn: conn, ctl: newGDMControl(time.Now), devices: devices, done: make(chan struct{})}
	cs.ctl.arm(env)
	go cs.loop()
	defer cs.Close()

	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan string, 3*n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("cam%d", i)
			before := gdmMultiValue(i)
			if r := cs.Control(ctx, name, ControlRequest{Op: OpGet}, ControlOptions{}); r.Err != "" || int64(r.Raw) != before {
				errs <- fmt.Sprintf("camera %d first get: %+v", i, r)
				return
			}
			want := gdmTarget(before, LensBoth, uint8((i+1)%3))
			r := cs.Control(ctx, name, ControlRequest{Op: OpSet, Lens: LensBoth, Mode: uint8((i + 1) % 3)}, ControlOptions{WriteOnly: true})
			if r.Err != "" || r.Accepted != "yes" || int64(r.Target) != want || int64(r.BeforeRaw) != before {
				errs <- fmt.Sprintf("camera %d set: %+v", i, r)
				return
			}
			if r := cs.Control(ctx, name, ControlRequest{Op: OpGet}, ControlOptions{}); r.Err != "" || int64(r.Raw) != want {
				errs <- fmt.Sprintf("camera %d second get: %+v (want %d)", i, r, want)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	conn.mu.Lock()
	defer conn.mu.Unlock()
	for i := 0; i < n; i++ {
		if ae := conn.m.devs[gdmMultiTID(i)].ae; len(ae) != 1 {
			t.Errorf("camera %d: %d 0xAE", i, len(ae))
		}
	}
	if conn.m.maxOut < 2 {
		t.Errorf("at most %d reads in flight at once: reads did not overlap", conn.m.maxOut)
	}
}
