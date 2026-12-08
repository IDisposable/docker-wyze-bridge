package main

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
)

// fakeServer models the Gwell server as seen through control sessions:
// only the NEWEST session gets answers. Each camera
// has its own night-vision value; a write becomes visible to reads only
// after `lag` reads (read-after-write lag). Each session runs every job
// as it comes, reads of different cameras at the same time, as gwell's
// session does (fakeConn.Control).
type fakeServer struct {
	mu        sync.Mutex
	gen       int // id of the newest session (control or not)
	nvm       map[string]int
	pending   map[string]int // written value not yet visible
	lagLeft   map[string]int
	lag       int
	aeSent    map[string]int
	opens     int
	live      int // control conns open now
	maxLive   int
	handshake int // handshakes running now
	maxHS     int

	openDelay time.Duration
	openErr   error
	failOpens int           // the next N handshakes fail (failErr, else errCtlHandshake)
	failErr   error         //
	attempts  int           // handshakes started
	hsTimes   []time.Time   // when each handshake started
	noAckWait time.Duration // how long an unanswered request waits
	jobDelay  time.Duration
	camDelay  map[string]time.Duration // extra time before a camera's job is answered
	inJob     int                      // Control calls running now, all sessions
	maxInJob  int
	dropWrite bool // the camera ignores the 0xAE
	dropReads int  // the next N reads are ACKed but never answered
	// dropReadsCam: the next N reads for that camera are ACKed but never
	// answered.
	dropReadsCam map[string]int
	// afterAE runs (under mu) right after an 0xAE goes out.
	afterAE func(s *fakeServer)
	// beforeRead runs (under mu) before each read is answered.
	beforeRead func(s *fakeServer)
	// afterNoReply runs (not under mu) when a read ends no-reply.
	afterNoReply func()
	// readOn lists, per camera, the session id each read was sent on.
	readOn         map[string][]int
	panicOnControl bool
}

func newFakeServer() *fakeServer {
	return &fakeServer{
		nvm:       map[string]int{"camA": 0x0000, "camB": 0x0000},
		pending:   map[string]int{},
		lagLeft:   map[string]int{},
		aeSent:    map[string]int{},
		readOn:    map[string][]int{},
		noAckWait: 30 * time.Millisecond,
		jobDelay:  2 * time.Millisecond,
		openDelay: 5 * time.Millisecond,
	}
}

func (s *fakeServer) appOpened() { s.mu.Lock(); s.gen++; s.mu.Unlock() }

func (s *fakeServer) totalAE() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, v := range s.aeSent {
		n += v
	}
	return n
}

func (s *fakeServer) open(ctx context.Context, camID string, locked func() bool) (ctlConn, error) {
	if !locked() {
		return nil, errCtlSpacing
	}
	s.mu.Lock()
	s.handshake++
	if s.handshake > s.maxHS {
		s.maxHS = s.handshake
	}
	s.attempts++
	s.hsTimes = append(s.hsTimes, time.Now())
	d, oerr := s.openDelay, s.openErr
	if s.failOpens > 0 {
		s.failOpens--
		oerr = errCtlHandshake
		if s.failErr != nil {
			oerr = s.failErr
		}
	}
	s.mu.Unlock()
	t := time.NewTimer(d)
	defer t.Stop()
	var err error
	select {
	case <-t.C:
	case <-ctx.Done():
		err = ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handshake--
	if err != nil {
		return nil, err
	}
	if oerr != nil {
		return nil, oerr
	}
	s.gen++
	s.opens++
	s.live++
	if s.live > s.maxLive {
		s.maxLive = s.live
	}
	return &fakeConn{s: s, id: s.gen}, nil
}

// fakeConn runs jobs for different cameras at the same time, reads
// included, as the real session does.
type fakeConn struct {
	s      *fakeServer
	id     int
	closed atomic.Bool
}

func (c *fakeConn) Alive() bool { return !c.closed.Load() }

func (c *fakeConn) Close() {
	if c.closed.Swap(true) {
		return
	}
	c.s.mu.Lock()
	c.s.live--
	c.s.mu.Unlock()
}

// answered reports whether this session is the newest (under s.mu).
func (c *fakeConn) answeredLocked() bool { return c.id == c.s.gen && !c.closed.Load() }

func (c *fakeConn) wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func fail(req gwell.ControlRequest, err, detail string) gwell.ControlResult {
	return ctlFail(req, err, detail)
}

// readLocked returns the value a read sees now.
func (c *fakeConn) readLocked(cam string) int {
	if p, ok := c.s.pending[cam]; ok {
		if c.s.lagLeft[cam] <= 0 {
			c.s.nvm[cam] = p
			delete(c.s.pending, cam)
		} else {
			c.s.lagLeft[cam]--
		}
	}
	return c.s.nvm[cam]
}

func (c *fakeConn) Control(ctx context.Context, cam string, req gwell.ControlRequest, opt gwell.ControlOptions) gwell.ControlResult {
	if c.s.panicOnControl {
		panic("boom")
	}
	if c.closed.Load() {
		return fail(req, "session-lost", "before-write")
	}
	c.s.mu.Lock()
	c.s.inJob++
	c.s.maxInJob = max(c.s.maxInJob, c.s.inJob)
	delay := c.s.jobDelay + c.s.camDelay[cam]
	c.s.mu.Unlock()
	defer func() {
		c.s.mu.Lock()
		c.s.inJob--
		c.s.mu.Unlock()
	}()
	if !c.wait(ctx, delay) {
		return fail(req, "internal", "timeout")
	}
	if c.closed.Load() {
		return fail(req, "session-lost", "before-write")
	}
	noAck := c.s.noAckWait
	if opt.ReadWait > 0 && opt.ReadWait < noAck {
		noAck = opt.ReadWait
	}
	// Read (a get, or a set's read-first).
	c.s.mu.Lock()
	c.s.readOn[cam] = append(c.s.readOn[cam], c.id)
	if c.s.beforeRead != nil {
		c.s.beforeRead(c.s)
	}
	if !c.answeredLocked() {
		c.s.mu.Unlock()
		if !c.wait(ctx, noAck) {
			return fail(req, "internal", "timeout")
		}
		return fail(req, "read-failed", "no-b7-ack")
	}
	if c.s.dropReads > 0 || c.s.dropReadsCam[cam] > 0 {
		if c.s.dropReadsCam[cam] > 0 {
			c.s.dropReadsCam[cam]--
		} else {
			c.s.dropReads--
		}
		hook := c.s.afterNoReply
		c.s.mu.Unlock()
		if !c.wait(ctx, noAck) {
			return fail(req, "internal", "timeout")
		}
		if hook != nil {
			hook()
		}
		return fail(req, "read-failed", "no-reply")
	}
	before := c.readLocked(cam)
	if req.Op != gwell.OpSet {
		c.s.mu.Unlock()
		return gwell.ControlResult{Raw: before, BeforeRaw: -1, Target: -1}
	}
	if !opt.WriteOnly {
		c.s.mu.Unlock()
		panic("broker must use WriteOnly for sets")
	}
	target := before
	m := int(req.Mode)
	switch req.Lens {
	case gwell.LensBoth:
		target = m | m<<8
	case gwell.LensPan:
		target = before&^0xff | m
	case gwell.LensFixed:
		target = before&^0xff00 | m<<8
	}
	c.s.aeSent[cam]++
	if !c.s.dropWrite {
		c.s.pending[cam] = target
		c.s.lagLeft[cam] = c.s.lag
	}
	if c.s.afterAE != nil {
		c.s.afterAE(c.s)
	}
	ok := c.answeredLocked()
	c.s.mu.Unlock()
	if !ok {
		c.wait(ctx, noAck)
		return gwell.ControlResult{Err: "write-unanswered", Detail: "no-ae-ack", Raw: -1, BeforeRaw: before, Target: target, Accepted: "unknown"}
	}
	return gwell.ControlResult{Raw: -1, BeforeRaw: before, Target: target, Accepted: "yes", Changed: target != before}
}

var testTiming = brokerTiming{
	idle: 80 * time.Millisecond, maxAge: 10 * time.Second,
	confirmDelay: 10 * time.Millisecond, confirmSpacing: 10 * time.Millisecond,
	confirmWindow: 150 * time.Millisecond, confirmReadWait: 20 * time.Millisecond,
}

type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSink) logf(f string, a ...interface{}) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(f, a...))
	l.mu.Unlock()
}

func (l *logSink) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

func newTestBroker(t *testing.T, s *fakeServer) (*ctlBroker, *logSink) {
	t.Helper()
	logs := &logSink{}
	b := newCtlBroker(s.open, testTiming, logs.logf)
	t.Cleanup(b.shutdown)
	return b, logs
}

var (
	reqGet      = gwell.ControlRequest{Op: gwell.OpGet, Lens: gwell.LensBoth}
	reqSetBoth2 = gwell.ControlRequest{Op: gwell.OpSet, Lens: gwell.LensBoth, Mode: 2}
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestBrokerGetOK(t *testing.T) {
	s := newFakeServer()
	s.nvm["camA"] = 0x0102
	b, logs := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqGet)
	if r.Err != "" || r.Raw != 0x0102 {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(logs.all(), "gwell-control: session open ") {
		t.Fatalf("no open line: %q", logs.all())
	}
}

func TestBrokerSupersededReadRetriedOnce(t *testing.T) {
	s := newFakeServer()
	s.nvm["camA"] = 0x0201
	reads := 0
	s.beforeRead = func(s *fakeServer) {
		reads++
		if reads == 1 {
			s.gen++ // the Wyze app opens: our session is no longer newest
		}
	}
	b, logs := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqGet)
	if r.Err != "" || r.Raw != 0x0201 {
		t.Fatalf("%+v", r)
	}
	if s.opens != 2 {
		t.Fatalf("opens %d, want 2 (one retry on a fresh session)", s.opens)
	}
	waitFor(t, "superseded close", func() bool { return strings.Contains(logs.all(), "session closed (superseded)") })
}

func TestBrokerSupersededTwiceReadFails(t *testing.T) {
	s := newFakeServer()
	s.beforeRead = func(s *fakeServer) { s.gen++ }
	b, _ := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqGet)
	if r.Err != "read-failed" || r.Detail != "no-b7-ack" {
		t.Fatalf("%+v", r)
	}
	if s.opens != 2 {
		t.Fatalf("opens %d, want 2", s.opens)
	}
}

func TestBrokerUnansweredReadRetriedOnSameSession(t *testing.T) {
	s := newFakeServer()
	s.nvm["camA"] = 0x0201
	s.dropReads = 1
	b, logs := newSteadyBroker(t, s)
	r := b.control(context.Background(), "camA", reqGet)
	if r.Err != "" || r.Raw != 0x0201 {
		t.Fatalf("%+v", r)
	}
	if s.opens != 1 || fmt.Sprint(s.readOn["camA"]) != "[1 1]" {
		t.Fatalf("opens %d, reads on %v, want 1 open and both reads on it", s.opens, s.readOn["camA"])
	}
	if strings.Contains(logs.all(), "superseded") {
		t.Fatalf("a no-reply retired the session: %q", logs.all())
	}
}

func TestBrokerUnansweredTwiceReadFails(t *testing.T) {
	s := newFakeServer()
	s.dropReads = 5
	b, _ := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqGet)
	if r.Err != "read-failed" || r.Detail != "no-reply" {
		t.Fatalf("%+v", r)
	}
	if s.dropReads != 3 || s.opens != 1 {
		t.Fatalf("dropReads left %d (want 3: two reads), opens %d (want 1)", s.dropReads, s.opens)
	}
}

func TestBrokerSetAfterUnansweredReadSendsOneAE(t *testing.T) {
	s := newFakeServer()
	s.dropReads = 1
	b, _ := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Err != "" || !r.Confirmed || r.Raw != 0x0202 {
		t.Fatalf("%+v", r)
	}
	if s.aeSent["camA"] != 1 {
		t.Fatalf("0xAE sent %d times, want 1", s.aeSent["camA"])
	}
}

func TestBrokerSetBothConfirms(t *testing.T) {
	s := newFakeServer()
	s.nvm["camA"] = 0x0000
	b, _ := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqSetBoth2)
	want := gwell.ControlResult{Raw: 0x0202, BeforeRaw: 0, Target: 0x0202, Accepted: "yes", Changed: true, Confirmed: true}
	if r != want {
		t.Fatalf("%+v", r)
	}
	if s.totalAE() != 1 {
		t.Fatalf("ae %d", s.totalAE())
	}
}

func TestBrokerSetOneLensPreservesOther(t *testing.T) {
	s := newFakeServer()
	s.nvm["camA"] = 0x0201 // fixed=on, pan=off
	b, _ := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", gwell.ControlRequest{Op: gwell.OpSet, Lens: gwell.LensPan, Mode: 0})
	if r.Err != "" || !r.Confirmed || r.Raw != 0x0200 || r.BeforeRaw != 0x0201 {
		t.Fatalf("%+v", r)
	}
	r = b.control(context.Background(), "camA", gwell.ControlRequest{Op: gwell.OpSet, Lens: gwell.LensFixed, Mode: 1})
	if r.Err != "" || !r.Confirmed || r.Raw != 0x0100 {
		t.Fatalf("%+v", r)
	}
}

func TestBrokerStaleReReadThenConfirms(t *testing.T) {
	s := newFakeServer()
	s.lag = 2 // two confirm reads still see the old value
	b, _ := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Err != "" || !r.Confirmed || r.Raw != 0x0202 {
		t.Fatalf("%+v", r)
	}
}

func TestBrokerNeverSeenIsUnconfirmed(t *testing.T) {
	s := newFakeServer()
	s.dropWrite = true
	b, _ := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Err != "unconfirmed" || r.Detail != "value-not-seen" || r.Accepted != "yes" || r.Target != 0x0202 || r.Raw != 0 {
		t.Fatalf("%+v", r)
	}
	if s.totalAE() != 1 {
		t.Fatalf("ae %d", s.totalAE())
	}
}

// The 0xAE is never sent twice, even when the session is superseded right
// after it: confirmation re-reads run on a fresh session.
func TestBrokerWriteSupersededConfirmsOnFreshSession(t *testing.T) {
	s := newFakeServer()
	s.afterAE = func(s *fakeServer) { s.gen++ }
	b, _ := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Err != "" || !r.Confirmed || r.Accepted != "yes" || r.Raw != 0x0202 || r.BeforeRaw != 0 || !r.Changed {
		t.Fatalf("%+v", r)
	}
	if s.totalAE() != 1 {
		t.Fatalf("ae %d", s.totalAE())
	}
	if s.opens != 2 {
		t.Fatalf("opens %d", s.opens)
	}
}

func TestBrokerWriteSupersededUnknownWhenNotSeen(t *testing.T) {
	s := newFakeServer()
	s.dropWrite = true
	s.afterAE = func(s *fakeServer) { s.gen++ }
	b, _ := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Err != "write-unanswered" || r.Accepted != "unknown" || r.Target != 0x0202 {
		t.Fatalf("%+v", r)
	}
	if s.totalAE() != 1 {
		t.Fatalf("ae %d (the write must never be resent)", s.totalAE())
	}
}

// Superseded on every session: still exactly one 0xAE.
func TestBrokerWriteNeverResentWhenAlwaysSuperseded(t *testing.T) {
	s := newFakeServer()
	s.afterAE = func(s *fakeServer) { s.gen++ }
	s.beforeRead = func(s *fakeServer) {
		if s.aeSent["camA"] > 0 {
			s.gen++
		}
	}
	b, _ := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Accepted != "unknown" || r.Target != 0x0202 {
		t.Fatalf("%+v", r)
	}
	if s.totalAE() != 1 {
		t.Fatalf("ae %d", s.totalAE())
	}
}

func TestBrokerParallelSetsShareOneSession(t *testing.T) {
	s := newFakeServer()
	s.openDelay = 30 * time.Millisecond
	s.lag = 1
	b, _ := newTestBroker(t, s)
	deadline := 2 * time.Second
	var wg sync.WaitGroup
	res := make([]gwell.ControlResult, 2)
	start := time.Now()
	for i, cam := range []string{"camA", "camB"} {
		wg.Add(1)
		go func(i int, cam string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), deadline)
			defer cancel()
			res[i] = b.control(ctx, cam, reqSetBoth2)
		}(i, cam)
	}
	wg.Wait()
	took := time.Since(start)
	for i, r := range res {
		if r.Err != "" || !r.Confirmed {
			t.Fatalf("%d: %+v", i, r)
		}
	}
	if took > deadline {
		t.Fatalf("took %v", took)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maxHS != 1 || s.maxLive != 1 || s.opens != 1 {
		t.Fatalf("handshakes overlapped=%d live=%d opens=%d", s.maxHS, s.maxLive, s.opens)
	}
	if s.aeSent["camA"] != 1 || s.aeSent["camB"] != 1 {
		t.Fatalf("ae %v", s.aeSent)
	}
}

// parallel runs req for every camera at once and returns the results and
// the wall time the batch took.
func parallel(b *ctlBroker, cams []string, req gwell.ControlRequest, deadline time.Duration) ([]gwell.ControlResult, time.Duration) {
	var wg sync.WaitGroup
	res := make([]gwell.ControlResult, len(cams))
	start := time.Now()
	for i, cam := range cams {
		wg.Add(1)
		go func(i int, cam string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), deadline)
			defer cancel()
			res[i] = b.control(ctx, cam, req)
		}(i, cam)
	}
	wg.Wait()
	return res, time.Since(start)
}

func camNames(n int) []string {
	var cams []string
	for i := 0; i < n; i++ {
		cams = append(cams, fmt.Sprintf("cam%d", i))
	}
	return cams
}

// Sets for many cameras overlap on the one shared session: the batch
// takes about as long as one set, not N times as long.
func TestBrokerParallelSetsManyCamerasOverlap(t *testing.T) {
	const n = 6
	s := newFakeServer()
	s.jobDelay = 40 * time.Millisecond
	s.lag = 1
	b, _ := newSteadyBroker(t, s)
	one, single := parallel(b, []string{"solo"}, reqSetBoth2, 5*time.Second)
	if one[0].Err != "" || !one[0].Confirmed {
		t.Fatalf("single: %+v", one[0])
	}
	cams := camNames(n)
	res, took := parallel(b, cams, reqSetBoth2, 5*time.Second)
	for i, r := range res {
		if r.Err != "" || !r.Confirmed || r.Raw != 0x0202 {
			t.Fatalf("%s: %+v", cams[i], r)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if took > 2*single+100*time.Millisecond {
		t.Fatalf("%d parallel sets took %v, one took %v: they did not overlap", n, took, single)
	}
	if s.maxInJob < n {
		t.Fatalf("at most %d jobs ran at once, want %d", s.maxInJob, n)
	}
	if s.maxHS != 1 || s.maxLive != 1 || s.opens != 1 {
		t.Fatalf("handshakes overlapped=%d live=%d opens=%d", s.maxHS, s.maxLive, s.opens)
	}
	for _, cam := range cams {
		if s.aeSent[cam] != 1 {
			t.Fatalf("%s: %d 0xAE", cam, s.aeSent[cam])
		}
	}
}

// The shared session is superseded while several sets are in flight
// (some before their write, some after it). Every request still gets the
// right result under its own retry rules, no 0xAE is sent twice, and all
// the requests that need a fresh session share ONE new session.
func TestBrokerSupersededMidFlightSharesOneFreshSession(t *testing.T) {
	const n = 5
	s := newFakeServer()
	s.jobDelay = 20 * time.Millisecond
	s.camDelay = map[string]time.Duration{"cam1": 60 * time.Millisecond, "cam3": 60 * time.Millisecond}
	bumped := false
	s.afterAE = func(s *fakeServer) {
		if !bumped {
			bumped = true
			s.gen++ // the Wyze app opens right after the first write
		}
	}
	b, logs := newSteadyBroker(t, s)
	cams := camNames(n)
	res, _ := parallel(b, cams, reqSetBoth2, 5*time.Second)
	for i, r := range res {
		if r.Err != "" || !r.Confirmed || r.Raw != 0x0202 || r.Accepted != "yes" {
			t.Fatalf("%s: %+v", cams[i], r)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opens != 2 || s.maxLive != 1 || s.maxHS != 1 {
		t.Fatalf("opens=%d (want 2: one fresh session shared) live=%d handshakes=%d\n%s", s.opens, s.maxLive, s.maxHS, logs.all())
	}
	for _, cam := range cams {
		if s.aeSent[cam] != 1 {
			t.Fatalf("%s: %d 0xAE", cam, s.aeSent[cam])
		}
	}
}

// A session that reaches max age while another camera's job is running is
// not closed under that job: it takes no new jobs, the running job
// finishes on it, and the new request runs on a fresh session opened
// once the old one has closed.
func TestBrokerMaxAgeWaitsForRunningJobs(t *testing.T) {
	s := newFakeServer()
	s.nvm["camA"], s.nvm["camB"] = 0x0101, 0x0202
	s.camDelay = map[string]time.Duration{"camA": 300 * time.Millisecond}
	tm := testTiming
	tm.idle = time.Hour
	tm.maxAge = 50 * time.Millisecond
	logs := &logSink{}
	b := newCtlBroker(s.open, tm, logs.logf)
	t.Cleanup(b.shutdown)
	resA := make(chan gwell.ControlResult, 1)
	go func() { resA <- b.control(context.Background(), "camA", reqGet) }()
	waitFor(t, "camA's job", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.inJob == 1 })
	time.Sleep(100 * time.Millisecond) // past max age, camA still running
	rB := b.control(context.Background(), "camB", reqGet)
	rA := <-resA
	if rA.Err != "" || rA.Raw != 0x0101 {
		t.Fatalf("running job cut off: %+v", rA)
	}
	if rB.Err != "" || rB.Raw != 0x0202 {
		t.Fatalf("new request: %+v", rB)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opens != 2 || s.maxLive != 1 {
		t.Fatalf("opens=%d live=%d", s.opens, s.maxLive)
	}
	if !strings.Contains(logs.all(), "session closed (max-age)") {
		t.Fatalf("no max-age close: %q", logs.all())
	}
}

// newSteadyBroker is newTestBroker with an idle close far longer than any
// test, so a slow machine cannot add an open to a test that counts them.
func newSteadyBroker(t *testing.T, s *fakeServer) (*ctlBroker, *logSink) {
	t.Helper()
	logs := &logSink{}
	tm := testTiming
	tm.idle = time.Hour
	b := newCtlBroker(s.open, tm, logs.logf)
	t.Cleanup(b.shutdown)
	return b, logs
}

// One camera's first read is ACKed but not answered (no-reply) while
// other cameras' reads run beside it on the same session. The others get
// their own values there without waiting for it, and that camera retries
// on the same session and gets its own value. Nobody gets another
// camera's value, and one session serves everything.
func TestBrokerUnansweredReadDoesNotHoldOthers(t *testing.T) {
	const n = 4
	s := newFakeServer()
	s.noAckWait = 200 * time.Millisecond
	s.dropReadsCam = map[string]int{"cam0": 1}
	for i := 0; i < n; i++ {
		s.nvm[fmt.Sprintf("cam%d", i)] = 0x0100 + i
	}
	b, logs := newSteadyBroker(t, s)
	cams := camNames(n)
	res := make([]gwell.ControlResult, n)
	done := make(chan struct{})
	go func() { res[0] = b.control(context.Background(), "cam0", reqGet); close(done) }()
	waitFor(t, "cam0's read", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.readOn["cam0"]) == 1 })
	rest, took := parallel(b, cams[1:], reqGet, 5*time.Second)
	if took >= s.noAckWait {
		t.Fatalf("the other cameras took %v: they waited for the unanswered read (%v)", took, s.noAckWait)
	}
	<-done
	copy(res[1:], rest)
	for i, r := range res {
		if r.Err != "" || r.Raw != 0x0100+i {
			t.Fatalf("%s: %+v", cams[i], r)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if got := fmt.Sprint(s.readOn["cam0"]); got != "[1 1]" {
		t.Fatalf("cam0 read on sessions %s, want [1 1] (retried on the same session)", got)
	}
	for _, cam := range cams[1:] {
		if got := fmt.Sprint(s.readOn[cam]); got != "[1]" {
			t.Fatalf("%s read on sessions %s, want [1]", cam, got)
		}
	}
	if s.opens != 1 || s.maxLive != 1 {
		t.Fatalf("opens=%d (want 1) live=%d\n%s", s.opens, s.maxLive, logs.all())
	}
}

// A video handshake lands between a no-reply and its retry: the session
// was retired as superseded by a newer one, so the retry is not kept on it
// (where it would wait out a read with no ACK) but runs on a fresh session.
func TestBrokerNoReplyRetryMovesAfterVideoHandshake(t *testing.T) {
	s := newFakeServer()
	s.nvm["camA"] = 0x0102
	s.dropReads = 1
	s.noAckWait = 400 * time.Millisecond
	b, _ := newSteadyBroker(t, s)
	s.afterNoReply = func() {
		s.appOpened() // the video session is now the newest
		b.streamStarting()
	}
	start := time.Now()
	r := b.control(context.Background(), "camA", reqGet)
	took := time.Since(start)
	if r.Err != "" || r.Raw != 0x0102 {
		t.Fatalf("%+v", r)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if got := fmt.Sprint(s.readOn["camA"]); s.opens != 2 || got != "[1 3]" {
		t.Fatalf("opens=%d reads on %s, want 2 opens and reads on [1 3]", s.opens, got)
	}
	if took > 2*s.noAckWait-50*time.Millisecond {
		t.Fatalf("took %v: the retry waited on the superseded session", took)
	}
}

// The session is superseded as many cameras' reads go out together.
// Every read is in flight at once, so each request waits out one no-ACK
// wait, not one per camera, and all the retries share ONE fresh session.
func TestBrokerSupersededInFlightReadsFailTogether(t *testing.T) {
	const n = 6
	s := newFakeServer()
	s.noAckWait = 150 * time.Millisecond
	bumped := false
	s.beforeRead = func(s *fakeServer) {
		if !bumped {
			bumped = true
			s.gen++ // the Wyze app opens as the first read goes out
		}
	}
	for i := 0; i < n; i++ {
		s.nvm[fmt.Sprintf("cam%d", i)] = 0x0100 + i
	}
	b, logs := newSteadyBroker(t, s)
	cams := camNames(n)
	res, took := parallel(b, cams, reqGet, 5*time.Second)
	for i, r := range res {
		if r.Err != "" || r.Raw != 0x0100+i {
			t.Fatalf("%s: %+v", cams[i], r)
		}
	}
	if took > 2*s.noAckWait+100*time.Millisecond {
		t.Fatalf("%d gets took %v: their reads timed out one after another (one wait is %v)", n, took, s.noAckWait)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opens != 2 || s.maxLive != 1 || s.maxHS != 1 {
		t.Fatalf("opens=%d (want 2) live=%d handshakes=%d\n%s", s.opens, s.maxLive, s.maxHS, logs.all())
	}
	for _, cam := range cams {
		// Session 2 is the app's; the fresh control session is 3.
		if got := fmt.Sprint(s.readOn[cam]); got != "[1 3]" {
			t.Fatalf("%s read on sessions %s, want [1 3]", cam, got)
		}
	}
}

// The idle close is armed only when no job is running: a long job for
// one camera keeps the session open after another camera's short job
// ends, however long the idle period has passed since.
func TestBrokerIdleWaitsForEveryJob(t *testing.T) {
	s := newFakeServer()
	s.camDelay = map[string]time.Duration{"camA": 300 * time.Millisecond}
	b, logs := newTestBroker(t, s) // idle 80 ms
	resA := make(chan gwell.ControlResult, 1)
	go func() { resA <- b.control(context.Background(), "camA", reqGet) }()
	waitFor(t, "camA's job", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.inJob == 1 })
	if r := b.control(context.Background(), "camB", reqGet); r.Err != "" {
		t.Fatalf("camB: %+v", r)
	}
	time.Sleep(150 * time.Millisecond) // past the idle period; camA still running
	if strings.Contains(logs.all(), "session closed") {
		t.Fatalf("closed under a running job: %q", logs.all())
	}
	if r := <-resA; r.Err != "" {
		t.Fatalf("camA: %+v", r)
	}
	waitFor(t, "idle close", func() bool { return strings.Contains(logs.all(), "session closed (idle)") })
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opens != 1 {
		t.Fatalf("opens %d", s.opens)
	}
}

// Another camera's request retires the session at max age while a set is
// between two confirming re-reads. The set's next re-read runs on the
// fresh session, its 0xAE is never resent, and there are never two
// sessions at once.
func TestBrokerMaxAgeBetweenConfirmReads(t *testing.T) {
	s := newFakeServer()
	s.lag = 4 // several confirm reads see the old value
	tm := testTiming
	tm.idle = time.Hour
	tm.maxAge = 60 * time.Millisecond
	tm.confirmSpacing = 30 * time.Millisecond
	tm.confirmWindow = 2 * time.Second
	logs := &logSink{}
	b := newCtlBroker(s.open, tm, logs.logf)
	t.Cleanup(b.shutdown)
	resA := make(chan gwell.ControlResult, 1)
	go func() { resA <- b.control(context.Background(), "camA", reqSetBoth2) }()
	waitFor(t, "camA's write", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.aeSent["camA"] == 1 })
	time.Sleep(80 * time.Millisecond) // past max age, camA confirming
	if r := b.control(context.Background(), "camB", reqGet); r.Err != "" {
		t.Fatalf("camB: %+v", r)
	}
	rA := <-resA
	if rA.Err != "" || !rA.Confirmed || rA.Raw != 0x0202 {
		t.Fatalf("camA: %+v", rA)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Later sessions may reach max age too; what matters is one 0xAE and
	// never two sessions or handshakes at once.
	if s.aeSent["camA"] != 1 || s.opens < 2 || s.maxLive != 1 || s.maxHS != 1 {
		t.Fatalf("ae=%d opens=%d live=%d handshakes=%d", s.aeSent["camA"], s.opens, s.maxLive, s.maxHS)
	}
	if !strings.Contains(logs.all(), "session closed (max-age)") {
		t.Fatalf("no max-age close: %q", logs.all())
	}
}

// With the production constants, a get and a set fit their caps in the
// worst case. Requests for different cameras overlap on the shared
// session, reads included, so no request waits for another camera's job
// except to let a retired session drain before it closes, and no worst
// case depends on the number of cameras. The arithmetic is spelled out
// next to controlGetCap.
//
// open = max(ctlHandshakeGap, longest drain + ctlCloseGap) + token +
// handshake = max(18, 14 + 12) + 5 + 10 = 41 s. The longest drain is one
// set job (read + write = 14 s): a no-reply retry kept on the session
// (keepForRetry) starts no later than the retire and is a read + write
// too. A video handshake that holds the connect lock for its whole
// stagger (15 s) started the same 18 s clock, so the lock wait is inside
// the spacing wait, not added to it (ctlHandshakeGap >= cameraStagger).
//
//	get: 41 + 2*8 = 57 s <= 60 (the read and its same-session retry).
//	set: 41 + 2*8 + 6 + 15 + 4 = 82 s <= 90; the 0xAE goes out at 57 s,
//	     leaving 33 s >= the 21 s write budget.
//
// A session superseded under a request that found it open: its read gets
// no ACK (8 s) and the fresh session is an open counted from the retire.
// The read on the fresh session is the request's one retry, so nothing
// follows it (TestBrokerSupersededTwiceReadFails).
//
//	get: 8 + 41 + 8 = 57 s <= 60.
//	set: the 0xAE goes out by 8 + 41 + 8 = 57 s, leaving 33 s >= the
//	     write budget, and the set ends by 57 + 6 + 15 + 4 = 82 s.
//
// A session superseded under a request that had to open it first, and a
// handshake retry, are cut off by the cap or refused before the 0xAE by
// the write budget.
func TestCapsCoverWorstCase(t *testing.T) {
	const doc = "update the time limits in the timing notes in cmd/gwell-proxy/control.go and the comment at controlGetCap"
	gap := max(ctlHandshakeGap, ctlCloseGap)
	setJob := ctlReadWait + ctlWriteWait // the longest a retired session's users keep it (see above)
	open := max(gap, setJob+ctlCloseGap) + ctlTokenTimeout + ctlHandshakeTimeout
	read := 2 * ctlReadWait // a read and its same-session retry (no-reply)
	get := open + read
	if get > controlGetCap {
		t.Fatalf("get worst %v > cap %v: %s", get, controlGetCap, doc)
	}
	aeAt := open + read
	set := aeAt + ctlWriteWait + ctlConfirmWindow + ctlConfirmReadWait
	if set > controlSetCap {
		t.Fatalf("set worst %v > cap %v: %s", set, controlSetCap, doc)
	}
	if left := controlSetCap - aeAt; left < ctlMinWriteBudget {
		t.Fatalf("worst-case write has %v left < write budget %v: %s", left, ctlMinWriteBudget, doc)
	}
	if ctlLockWait < cameraStagger {
		t.Fatalf("lock wait %v shorter than a video handshake's hold %v", ctlLockWait, cameraStagger)
	}
	if ctlHandshakeGap < cameraStagger {
		t.Fatalf("handshake gap %v shorter than a video handshake's lock hold %v: the lock wait would add to it", ctlHandshakeGap, cameraStagger)
	}
	// The worst cases hold for any number of cameras only while every
	// admitted request gets a job slot of its own on the session.
	if gwell.MaxControlJobs < controlMaxConns {
		t.Fatalf("gwell.MaxControlJobs %d < controlMaxConns %d: a request could queue behind other cameras' jobs and the worst cases would grow with the number of cameras: %s",
			gwell.MaxControlJobs, controlMaxConns, doc)
	}
	// The idle close must not fire while a request waits between two of
	// its own jobs (the confirm delay and re-read spacing).
	if ctlIdleClose <= max(ctlConfirmDelay, ctlConfirmSpacing) {
		t.Fatalf("idle close %v would fire between a set's confirm reads: %s", ctlIdleClose, doc)
	}
	if open != 41*time.Second || get != 57*time.Second || set != 82*time.Second || aeAt != 57*time.Second {
		t.Fatalf("arithmetic drifted from the comment: open %v get %v set %v write at %v: %s",
			open, get, set, aeAt, doc)
	}
	// A session superseded under a request that found it open: the first
	// read (no ACK), then the one retry on the fresh session.
	supGet := ctlReadWait + open + ctlReadWait
	supAE := ctlReadWait + open + ctlReadWait
	supSet := supAE + ctlWriteWait + ctlConfirmWindow + ctlConfirmReadWait
	if supGet > controlGetCap || supSet > controlSetCap || controlSetCap-supAE < ctlMinWriteBudget {
		t.Fatalf("a superseded-session case does not fit its cap: get %v set %v write at %v: %s", supGet, supSet, supAE, doc)
	}
	if supGet != 57*time.Second || supAE != 57*time.Second || supSet != 82*time.Second {
		t.Fatalf("superseded-session arithmetic drifted from the comment: get %v, write at %v, set %v: %s",
			supGet, supAE, supSet, doc)
	}
	d := defaultBrokerTiming
	if d.confirmReadWait != ctlConfirmReadWait || d.confirmWindow != ctlConfirmWindow ||
		d.idle != ctlIdleClose || d.maxAge != ctlMaxAge ||
		d.handshakeGap != ctlHandshakeGap || d.closeGap != ctlCloseGap ||
		d.openBudget != ctlTokenTimeout+ctlHandshakeTimeout {
		t.Fatal("default timing drifted from the constants")
	}
	if ctlIdleClose != 20*time.Second || ctlMaxAge != 60*time.Second || ctlHandshakeGap != 18*time.Second || ctlCloseGap != 12*time.Second {
		t.Fatal("measured spacing constants changed: update the timing notes in cmd/gwell-proxy/control.go")
	}
}

func TestBrokerHandshakeFailure(t *testing.T) {
	s := newFakeServer()
	s.openErr = errCtlHandshake
	b, logs := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Err != "session-lost" || r.Detail != "handshake" || r.Accepted != "no" {
		t.Fatalf("%+v", r)
	}
	if r = b.control(context.Background(), "camA", reqGet); r.Err != "session-lost" || r.Detail != "handshake" {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(logs.all(), "session open failed (handshake)") {
		t.Fatal(logs.all())
	}
	if s.totalAE() != 0 {
		t.Fatal("ae sent")
	}
}

func TestBrokerLockWaitMapsToBusy(t *testing.T) {
	lock := newConnLock()
	lock.Lock() // a video handshake holds the connect lock
	tok := func(context.Context, string) *gwell.AccessToken { return &gwell.AccessToken{} }
	dial := func(context.Context, *gwell.AccessToken) (ctlConn, error) { t.Fatal("dialled"); return nil, nil }
	logs := &logSink{}
	b := newCtlBroker(newCtlOpener(tok, lock, 30*time.Millisecond, dial), testTiming, logs.logf)
	defer b.shutdown()
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Err != "busy" || r.Detail != "lock-wait" || r.Accepted != "no" {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(logs.all(), "open failed (lock-wait)") {
		t.Fatal(logs.all())
	}
}

// The connect lock is held only for the handshake: a video reconnect
// gets it while a set waits out its confirm window.
func TestStreamReconnectNotBlockedDuringConfirm(t *testing.T) {
	s := newFakeServer()
	s.lag = 1000 // never confirms: the set spends its whole window confirming
	lock := newConnLock()
	tok := func(context.Context, string) *gwell.AccessToken { return &gwell.AccessToken{} }
	dial := func(ctx context.Context, _ *gwell.AccessToken) (ctlConn, error) {
		return s.open(ctx, "", func() bool { return true })
	}
	b := newCtlBroker(newCtlOpener(tok, lock, time.Second, dial), testTiming, (&logSink{}).logf)
	defer b.shutdown()
	done := make(chan gwell.ControlResult, 1)
	go func() { done <- b.control(context.Background(), "camA", reqSetBoth2) }()
	waitFor(t, "the write", func() bool { return s.totalAE() == 1 })
	got := make(chan struct{})
	go func() {
		lock.Lock()
		b.streamStarting()
		close(got)
	}()
	select {
	case <-got:
	case <-time.After(testTiming.confirmDelay):
		t.Fatal("connect lock held during the confirm wait")
	}
	lock.Unlock()
	r := <-done
	if r.Err != "unconfirmed" || r.Accepted != "yes" {
		t.Fatalf("%+v", r)
	}
	if s.totalAE() != 1 {
		t.Fatalf("ae %d", s.totalAE())
	}
}

func TestBrokerIdleClose(t *testing.T) {
	s := newFakeServer()
	b, logs := newTestBroker(t, s)
	if r := b.control(context.Background(), "camA", reqGet); r.Err != "" {
		t.Fatalf("%+v", r)
	}
	// Warm reuse inside the idle window.
	if r := b.control(context.Background(), "camB", reqGet); r.Err != "" {
		t.Fatalf("%+v", r)
	}
	if s.opens != 1 {
		t.Fatalf("opens %d, want warm reuse", s.opens)
	}
	waitFor(t, "idle close", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.live == 0
	})
	waitFor(t, "idle log", func() bool { return strings.Contains(logs.all(), "session closed (idle)") })
	b.mu.Lock()
	cur := b.cur
	b.mu.Unlock()
	if cur != nil {
		t.Fatal("cur not cleared")
	}
}

func TestBrokerStreamStartingRetiresIdleSession(t *testing.T) {
	s := newFakeServer()
	b, logs := newTestBroker(t, s)
	b.control(context.Background(), "camA", reqGet)
	b.streamStarting()
	waitFor(t, "close", func() bool { return strings.Contains(logs.all(), "session closed (stream-reconnect)") })
	b.control(context.Background(), "camA", reqGet)
	if s.opens != 2 {
		t.Fatalf("opens %d", s.opens)
	}
}

func TestBrokerShutdownClosesSession(t *testing.T) {
	s := newFakeServer()
	s.lag = 1000
	b := newCtlBroker(s.open, brokerTiming{idle: time.Hour, maxAge: time.Hour,
		confirmDelay: time.Millisecond, confirmSpacing: time.Millisecond,
		confirmWindow: time.Hour, confirmReadWait: time.Millisecond}, (&logSink{}).logf)
	before := runtime.NumGoroutine()
	done := make(chan gwell.ControlResult, 1)
	go func() { done <- b.control(context.Background(), "camA", reqSetBoth2) }()
	waitFor(t, "the write", func() bool { return s.totalAE() == 1 })
	b.shutdown()
	select {
	case r := <-done:
		// The write went out, so it is never reported as not accepted.
		if r.Accepted == "no" || r.Target != 0x0202 {
			t.Fatalf("%+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("request outlived shutdown")
	}
	s.mu.Lock()
	live := s.live
	s.mu.Unlock()
	if live != 0 {
		t.Fatalf("live %d", live)
	}
	if r := b.control(context.Background(), "camA", reqGet); r.Err != "session-lost" || r.Detail != "shutdown" {
		t.Fatalf("%+v", r)
	}
	b.shutdown() // twice is fine
	var nilB *ctlBroker
	nilB.shutdown()
	nilB.streamStarting()
	waitFor(t, "goroutines to exit", func() bool { return runtime.NumGoroutine() <= before })
}

func TestBrokerShutdownDuringOpen(t *testing.T) {
	s := newFakeServer()
	s.openDelay = time.Hour
	b := newCtlBroker(s.open, testTiming, (&logSink{}).logf)
	done := make(chan gwell.ControlResult, 1)
	go func() { done <- b.control(context.Background(), "camA", reqGet) }()
	waitFor(t, "handshake", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.handshake == 1 })
	b.shutdown()
	select {
	case r := <-done:
		if r.Err != "session-lost" || r.Detail != "shutdown" {
			t.Fatalf("%+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("open not cut by shutdown")
	}
}

func TestBrokerPanicContained(t *testing.T) {
	s := newFakeServer()
	s.panicOnControl = true
	b, _ := newTestBroker(t, s)
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Err != "internal" || r.Detail != "panic" || r.Accepted != "no" {
		t.Fatalf("%+v", r)
	}
	// The session was released: the next request still works.
	s.panicOnControl = false
	b.mu.Lock()
	users := -1
	if b.cur != nil {
		users = b.cur.users
	}
	b.mu.Unlock()
	if users > 0 {
		t.Fatalf("session still held (users %d)", users)
	}
	if r := b.control(context.Background(), "camA", reqGet); r.Err != "" {
		t.Fatalf("%+v", r)
	}
	// A panicking opener is a handshake failure, not a crash.
	b2 := newCtlBroker(func(context.Context, string, func() bool) (ctlConn, error) { panic("open") }, testTiming, (&logSink{}).logf)
	defer b2.shutdown()
	if r := b2.control(context.Background(), "camA", reqGet); r.Err != "session-lost" || r.Detail != "handshake" {
		t.Fatalf("%+v", r)
	}
}

func TestBrokerCallerTimeout(t *testing.T) {
	s := newFakeServer()
	s.openDelay = time.Hour
	b, _ := newTestBroker(t, s)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	r := b.control(ctx, "camA", reqSetBoth2)
	if r.Err != "internal" || r.Detail != "timeout" || r.Accepted != "no" {
		t.Fatalf("%+v", r)
	}
}

func TestBrokerMaxAgeAndDeadSession(t *testing.T) {
	s := newFakeServer()
	logs := &logSink{}
	tm := testTiming
	tm.maxAge = 20 * time.Millisecond
	tm.idle = time.Hour
	b := newCtlBroker(s.open, tm, logs.logf)
	defer b.shutdown()
	b.control(context.Background(), "camA", reqGet)
	time.Sleep(30 * time.Millisecond)
	b.control(context.Background(), "camA", reqGet)
	if s.opens != 2 || !strings.Contains(logs.all(), "session closed (max-age)") {
		t.Fatalf("opens %d logs %q", s.opens, logs.all())
	}
	b.mu.Lock()
	b.cur.conn.Close() // the socket died under an idle session
	b.mu.Unlock()
	b.control(context.Background(), "camA", reqGet)
	if s.opens != 3 {
		t.Fatalf("opens %d", s.opens)
	}
	waitFor(t, "dead log", func() bool { return strings.Contains(logs.all(), "session closed (dead)") })
}

// Log lines carry a reason and a duration, never camera IDs or errors.
func TestBrokerLogsCarryNoIDs(t *testing.T) {
	s := newFakeServer()
	s.afterAE = func(s *fakeServer) { s.gen++ }
	b, logs := newTestBroker(t, s)
	b.control(context.Background(), "SECRETCAMID", reqSetBoth2)
	b.streamStarting()
	s.openErr = errors.New("dial 10.0.0.1:51700 token=abc")
	b.control(context.Background(), "SECRETCAMID", reqGet)
	b.shutdown()
	out := logs.all()
	if out == "" {
		t.Fatal("no logs")
	}
	for _, bad := range []string{"SECRETCAMID", "10.0.0.1", "token", "abc", "{"} {
		if strings.Contains(out, bad) {
			t.Fatalf("log leaks %q:\n%s", bad, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "gwell-control: session ") {
			t.Fatalf("unexpected line %q", line)
		}
	}
}

type fakeStream struct{ up atomic.Bool }

func (f *fakeStream) Streaming() bool { return f.up.Load() }

func TestCamControlGatesOnStream(t *testing.T) {
	s := newFakeServer()
	b, _ := newTestBroker(t, s)
	st := &fakeStream{}
	c := &camControl{stream: st, broker: b, camID: "camA"}
	if c.ControlReady() {
		t.Fatal("ready while connecting")
	}
	r := c.Control(context.Background(), reqSetBoth2)
	if r.Err != "not-streaming" || r.Detail != "connecting" || r.Accepted != "no" || s.opens != 0 {
		t.Fatalf("%+v opens=%d", r, s.opens)
	}
	st.up.Store(true)
	if r := c.Control(context.Background(), reqGet); r.Err != "" || !c.ControlReady() {
		t.Fatalf("%+v", r)
	}
}

func TestConnLock(t *testing.T) {
	l := newConnLock()
	l.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := l.LockCtx(ctx); err == nil {
		t.Fatal("locked twice")
	}
	go l.Unlock() // unlocking from another goroutine is allowed (streamCamera does)
	if err := l.LockCtx(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A video handshake that held the connect lock before the control session
// opened is older: the control session is not retired, and two parallel
// sets still share it (one open).
func TestParallelSetsBehindVideoHandshakeShareOneSession(t *testing.T) {
	s := newFakeServer()
	lock := newConnLock()
	tok := func(context.Context, string) *gwell.AccessToken { return &gwell.AccessToken{} }
	dial := func(ctx context.Context, _ *gwell.AccessToken) (ctlConn, error) {
		return s.open(ctx, "", func() bool { return true })
	}
	b := newCtlBroker(newCtlOpener(tok, lock, time.Second, dial), testTiming, (&logSink{}).logf)
	defer b.shutdown()
	lock.Lock() // a video reconnect starts its handshake
	b.streamStarting()
	s.appOpened() // ... and becomes the newest session
	var wg sync.WaitGroup
	res := make([]gwell.ControlResult, 2)
	for i, cam := range []string{"camA", "camB"} {
		wg.Add(1)
		go func(i int, cam string) {
			defer wg.Done()
			res[i] = b.control(context.Background(), cam, reqSetBoth2)
		}(i, cam)
	}
	time.Sleep(20 * time.Millisecond) // both wait behind the video handshake
	lock.Unlock()
	wg.Wait()
	for i, r := range res {
		if r.Err != "" || !r.Confirmed {
			t.Fatalf("%d: %+v", i, r)
		}
	}
	if s.opens != 1 {
		t.Fatalf("opens %d, want 1", s.opens)
	}
}

// A video handshake that starts after the control handshake (before the
// broker installs the session) is newer: the session serves only the job
// that opened it.
func TestVideoHandshakeAfterOpenRetiresSession(t *testing.T) {
	s := newFakeServer()
	var b *ctlBroker
	lock := newConnLock()
	tok := func(context.Context, string) *gwell.AccessToken { return &gwell.AccessToken{} }
	dial := func(ctx context.Context, _ *gwell.AccessToken) (ctlConn, error) {
		c, err := s.open(ctx, "", func() bool { return true })
		b.streamStarting() // as if a video handshake slipped in right after
		return c, err
	}
	b = newCtlBroker(newCtlOpener(tok, lock, time.Second, dial), testTiming, (&logSink{}).logf)
	defer b.shutdown()
	b.control(context.Background(), "camA", reqGet)
	b.control(context.Background(), "camA", reqGet)
	if s.opens != 2 {
		t.Fatalf("opens %d, want 2", s.opens)
	}
}

// ---------------------------------------------------------------------
// Handshake spacing and the handshake retry
// ---------------------------------------------------------------------

func spacedTiming(hsGap, closeGap time.Duration) brokerTiming {
	tm := testTiming
	tm.handshakeGap, tm.closeGap, tm.openBudget = hsGap, closeGap, 10*time.Millisecond
	return tm
}

func (s *fakeServer) hsTime(i int) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hsTimes[i]
}

func (s *fakeServer) nAttempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts
}

// killCur makes the warm session dead, so the next request opens anew.
func killCur(b *ctlBroker) {
	b.mu.Lock()
	b.cur.conn.Close()
	b.mu.Unlock()
}

func TestOpenWaitsHandshakeGapAfterControlHandshake(t *testing.T) {
	const gap = 100 * time.Millisecond
	s := newFakeServer()
	b := newCtlBroker(s.open, spacedTiming(gap, 0), (&logSink{}).logf)
	defer b.shutdown()
	if r := b.control(context.Background(), "camA", reqGet); r.Err != "" {
		t.Fatalf("%+v", r)
	}
	killCur(b)
	if r := b.control(context.Background(), "camA", reqGet); r.Err != "" {
		t.Fatalf("%+v", r)
	}
	if d := s.hsTime(1).Sub(s.hsTime(0)); d < gap {
		t.Fatalf("second handshake %v after the first, want >= %v", d, gap)
	}
}

func TestOpenWaitsHandshakeGapAfterVideoHandshake(t *testing.T) {
	const gap = 100 * time.Millisecond
	s := newFakeServer()
	b := newCtlBroker(s.open, spacedTiming(gap, 0), (&logSink{}).logf)
	defer b.shutdown()
	video := time.Now()
	b.streamStarting()
	if r := b.control(context.Background(), "camA", reqGet); r.Err != "" {
		t.Fatalf("%+v", r)
	}
	if d := s.hsTime(0).Sub(video); d < gap {
		t.Fatalf("control handshake %v after the video one, want >= %v", d, gap)
	}
}

func TestOpenWaitsCloseGap(t *testing.T) {
	const gap = 100 * time.Millisecond
	s := newFakeServer()
	logs := &logSink{}
	b := newCtlBroker(s.open, spacedTiming(0, gap), logs.logf)
	defer b.shutdown()
	b.control(context.Background(), "camA", reqGet)
	b.streamStarting() // retires and closes the idle session
	waitFor(t, "close", func() bool { return strings.Contains(logs.all(), "session closed (stream-reconnect)") })
	b.mu.Lock()
	closed := b.lastClose
	b.mu.Unlock()
	if closed.IsZero() {
		t.Fatal("close not recorded")
	}
	if r := b.control(context.Background(), "camA", reqGet); r.Err != "" {
		t.Fatalf("%+v", r)
	}
	if d := s.hsTime(1).Sub(closed); d < gap {
		t.Fatalf("handshake %v after the close, want >= %v", d, gap)
	}
}

// The spacing wait does not hold the connect lock: a video handshake takes
// it mid-wait, and the control open then re-checks under the lock and
// waits the gap again from that video handshake.
func TestSpacingWaitDoesNotHoldConnectLock(t *testing.T) {
	const gap = 150 * time.Millisecond
	s := newFakeServer()
	lock := newConnLock()
	var tokens atomic.Int32 // one per opener call
	tok := func(context.Context, string) *gwell.AccessToken { tokens.Add(1); return &gwell.AccessToken{} }
	dial := func(ctx context.Context, _ *gwell.AccessToken) (ctlConn, error) {
		return s.open(ctx, "", func() bool { return true })
	}
	b := newCtlBroker(newCtlOpener(tok, lock, time.Second, dial), spacedTiming(gap, 0), (&logSink{}).logf)
	defer b.shutdown()
	if r := b.control(context.Background(), "camA", reqGet); r.Err != "" {
		t.Fatalf("%+v", r)
	}
	killCur(b)
	done := make(chan gwell.ControlResult, 1)
	go func() { done <- b.control(context.Background(), "camA", reqGet) }()
	time.Sleep(gap / 3) // the request is in its spacing wait
	ctx, cancel := context.WithTimeout(context.Background(), gap/3)
	defer cancel()
	if err := lock.LockCtx(ctx); err != nil {
		t.Fatal("connect lock held during the spacing wait")
	}
	video := time.Now()
	b.streamStarting()
	// Hold the lock past the original spacing deadline (but not the new
	// one), so the waiter wakes, queues for the lock, finds the gap not
	// met under it, lets it go and waits again.
	time.Sleep(gap * 5 / 6)
	lock.Unlock()
	if r := <-done; r.Err != "" {
		t.Fatalf("%+v", r)
	}
	if n := s.nAttempts(); n != 2 {
		t.Fatalf("attempts %d", n)
	}
	if n := tokens.Load(); n != 3 {
		t.Fatalf("opener calls %d, want 3 (the second open re-checked under the lock and looped)", n)
	}
	if d := s.hsTime(1).Sub(video); d < gap {
		t.Fatalf("control handshake %v after the video one, want >= %v", d, gap)
	}
}

func TestHandshakeFailureRetriedOnceAfterGap(t *testing.T) {
	const gap = 80 * time.Millisecond
	s := newFakeServer()
	s.failOpens = 1
	s.failErr = &ctlStageErr{stage: "initinfo"}
	logs := &logSink{}
	b := newCtlBroker(s.open, spacedTiming(gap, 0), logs.logf)
	defer b.shutdown()
	r := b.control(context.Background(), "camA", reqGet)
	if r.Err != "" {
		t.Fatalf("%+v", r)
	}
	if n := s.nAttempts(); n != 2 {
		t.Fatalf("attempts %d", n)
	}
	if d := s.hsTime(1).Sub(s.hsTime(0)); d < gap {
		t.Fatalf("retry %v after the failed handshake, want >= %v", d, gap)
	}
	out := logs.all()
	if !strings.Contains(out, "session open failed (handshake) at initinfo ") || !strings.Contains(out, ", retrying") {
		t.Fatal(out)
	}
}

func TestHandshakeRetriedOnceThenFails(t *testing.T) {
	s := newFakeServer()
	s.failOpens = 10
	logs := &logSink{}
	b := newCtlBroker(s.open, spacedTiming(30*time.Millisecond, 0), logs.logf)
	defer b.shutdown()
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Err != "session-lost" || r.Detail != "handshake" || r.Accepted != "no" {
		t.Fatalf("%+v", r)
	}
	if n := s.nAttempts(); n != 2 {
		t.Fatalf("attempts %d, want 2", n)
	}
	if s.totalAE() != 0 {
		t.Fatal("ae sent")
	}
	if c := strings.Count(logs.all(), "session open failed (handshake)"); c != 2 {
		t.Fatalf("%d failure lines:\n%s", c, logs.all())
	}
}

func TestHandshakeNoRetryWhenBudgetShort(t *testing.T) {
	s := newFakeServer()
	s.failOpens = 10
	tm := spacedTiming(100*time.Millisecond, 0)
	tm.openBudget = 100 * time.Millisecond
	logs := &logSink{}
	b := newCtlBroker(s.open, tm, logs.logf)
	defer b.shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	r := b.control(ctx, "camA", reqGet)
	if r.Err != "session-lost" || r.Detail != "handshake" {
		t.Fatalf("%+v", r)
	}
	if n := s.nAttempts(); n != 1 {
		t.Fatalf("attempts %d, want 1 (no time to retry)", n)
	}
	if strings.Contains(logs.all(), "retrying") {
		t.Fatal(logs.all())
	}
}

func TestSetAfterRetriedOpenSendsOneAE(t *testing.T) {
	s := newFakeServer()
	s.failOpens = 1
	b := newCtlBroker(s.open, spacedTiming(40*time.Millisecond, 0), (&logSink{}).logf)
	defer b.shutdown()
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Err != "" || !r.Confirmed || r.Raw != 0x0202 {
		t.Fatalf("%+v", r)
	}
	if s.totalAE() != 1 {
		t.Fatalf("ae %d", s.totalAE())
	}
	if n := s.nAttempts(); n != 2 {
		t.Fatalf("attempts %d", n)
	}
}

// A video reconnect right after the 0xAE supersedes the session; the
// confirm reads need a fresh one, which waits out the spacing even past
// the confirm window (as in production: 18 s gap > 15 s window). The late
// read still confirms, and the 0xAE is not resent.
func TestConfirmAfterSupersededWriteWaitsGap(t *testing.T) {
	const gap = 200 * time.Millisecond // > testTiming.confirmWindow
	s := newFakeServer()
	var b *ctlBroker
	var video time.Time
	s.afterAE = func(s *fakeServer) {
		s.gen++
		video = time.Now()
		b.streamStarting()
	}
	b = newCtlBroker(s.open, spacedTiming(gap, 0), (&logSink{}).logf)
	defer b.shutdown()
	r := b.control(context.Background(), "camA", reqSetBoth2)
	if r.Err != "" || !r.Confirmed || r.Raw != 0x0202 {
		t.Fatalf("%+v", r)
	}
	if s.totalAE() != 1 {
		t.Fatalf("ae %d", s.totalAE())
	}
	if d := s.hsTime(1).Sub(video); d < gap {
		t.Fatalf("confirm session's handshake %v after the video one, want >= %v", d, gap)
	}
}

func TestOpenerStageWords(t *testing.T) {
	lock := newConnLock()
	nilTok := func(context.Context, string) *gwell.AccessToken { return nil }
	tok := func(context.Context, string) *gwell.AccessToken { return &gwell.AccessToken{} }
	failDial := func(context.Context, *gwell.AccessToken) (ctlConn, error) {
		return nil, &gwell.ControlHandshakeError{Stage: "certify"}
	}
	for _, c := range []struct {
		open ctlOpenFunc
		want string
	}{
		{newCtlOpener(nilTok, lock, time.Second, failDial), "(handshake) at token "},
		{newCtlOpener(tok, lock, time.Second, failDial), "(handshake) at certify "},
	} {
		logs := &logSink{}
		b := newCtlBroker(c.open, testTiming, logs.logf)
		r := b.control(context.Background(), "camA", reqGet)
		b.shutdown()
		if r.Err != "session-lost" || r.Detail != "handshake" {
			t.Fatalf("%+v", r)
		}
		if !strings.Contains(logs.all(), c.want) {
			t.Fatalf("want %q in\n%s", c.want, logs.all())
		}
	}
	if handshakeStage(&ctlStageErr{stage: "10.0.0.1"}) != "" || handshakeStage(errors.New("initinfo")) != "" {
		t.Fatal("stage not whitelisted")
	}
}
