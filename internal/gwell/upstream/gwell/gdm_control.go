// gdm_control.go: the night-vision get/set state machine. It runs on a
// dedicated control session (gdm_session.go), never on a video session:
// the Gwell server answers settings traffic only on the account's newest
// session.
//
// Concurrency: up to MaxControlJobs jobs run at once on one session, so
// requests for different cameras overlap. Every frame we send gets a
// fresh sqnum from the session, and every whole reply names the frame it
// answers:
//
//   - an ACK carries our frame's sqnum in [12:16] (with sub 0xB7 or 0xAE);
//   - a 0xB8 echoes the 0xB7's sqnum in [16:20];
//   - a 0xAF echoes the 0xAE's sqnum in [16:20] and its msg_id in [48:52].
//
// So each whole reply is matched to exactly one job by sqnum, and every
// step of every job runs side by side with other jobs': the 0xB7 read and
// its reply, the 0xAE, its ACK and its 0xAF, the confirm delay and
// spacing, and every timeout. Each active job may have its read in
// flight at the same time.
//
// Correlation. A reply is delivered only to the active job whose
// in-flight frame it names. A reply that names no such frame (late, or
// for a read that ended, was abandoned or was already answered) is ACKed
// as the protocol requires and otherwise dropped: it reaches no job and
// changes no state. A read that ended without its reply is not tracked
// further; its reply, should it come, is such an unmatched reply.
//
// A 0xB8 arrives as 0x70 fragments, reassembled before the echoed sqnum
// can be seen, keyed by (peer ID, fragment sqnum) as the native receiver
// keys them. On a live session with two cameras reading alternately, every
// fragment of every reply carries the same peer ID, and the fragment
// sqnum is the same within one reply and different for every reply: it
// comes from one large counter for the whole session (it rises by more
// than a thousand between consecutive replies, across cameras), not from
// a small counter per camera. So replies in flight together reassemble
// under different keys. If two replies ever do share a key, the
// reassembler (gdm_wire.go) discards that key's set as soon as their
// fragments disagree; both reads then end without a reply. Two replies
// of the same length under one key whose fragments each fill a distinct
// index before any index repeats cannot be told apart there, and would
// be joined; correlation rests on the server never stamping two replies
// with the same fragment sqnum (see gdmReassembler). The
// reassembler is never emptied when a read ends (other reads are in
// flight): partials expire by their TTL and caps, and completed keys stay
// in its done-set for gdmFragDoneTTL so a resent fragment of a reply
// that was already delivered is ignored.
//
// Threading model:
//
//   - Every send, every sqnum, the reassembler and the active jobs are
//     owned by the control session's read-loop goroutine. tick() and
//     onDatagram() are only called from there; they never block (no
//     channel waits, no sleeps, no locks), and a panic inside them is
//     recovered, fails every active job and disables control for the rest
//     of that session.
//   - Control() runs on a caller goroutine. It touches only atomics and
//     channels: it hands a job over through ctl.jobs and waits on the
//     job's own result channel (cap 1; the session never blocks on it).
//   - A job abandoned by its caller (timeout) before its 0xAE was sent is
//     dropped by the session without sending one: the job's state is a
//     single atomic, moved pending->sentAE by the session just before the
//     0xAE goes out, or pending->abandoned by the caller. Only one wins.
//
// Nothing in this file logs.
package gwell

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// ControlOp selects a read (OpGet) or a guarded write (OpSet).
type ControlOp int

const (
	OpGet ControlOp = iota
	OpSet
)

// ControlLens selects the lens(es) a set changes.
type ControlLens int

const (
	LensBoth ControlLens = iota
	LensPan
	LensFixed
)

// ControlRequest is one get or set. Mode: 0 auto, 1 off, 2 on.
type ControlRequest struct {
	Op   ControlOp
	Lens ControlLens
	Mode uint8
}

// ControlOptions tune one job on a ControlSession.
//
// WriteOnly ends a set as soon as the 0xAF reply is in: the result is
// Err "", Accepted "yes", Confirmed false, Raw -1, with BeforeRaw and
// Target set. The caller then confirms with its own reads (which may run
// on a later session). ReadWait, when > 0, replaces gdmReadWait for the
// job's read.
type ControlOptions struct {
	WriteOnly bool
	ReadWait  time.Duration
}

// ControlResult is the outcome. Err == "" means ok. Err and Detail use
// the socket-contract vocabulary. Raw and BeforeRaw are -1 when unknown;
// once the 0xAE went out, BeforeRaw is the value the set read first.
// Accepted is "" for a get and "no" | "yes" | "unknown" for a set.
// Target is the value the 0xAE carried, or -1 when no 0xAE was sent; the
// registry uses it to tell a read that shows the write landed from a
// stale one.
type ControlResult struct {
	Err    string
	Detail string
	Code   int

	Raw, BeforeRaw, Target int

	Accepted string

	Changed, Confirmed bool
}

// Timing (socket contract 1.7).
const (
	gdmReadWait       = 8 * time.Second  // get and read-first
	gdmConfirmWait    = 4 * time.Second  // each confirming re-read
	gdmConfirmDelay   = 3 * time.Second  // first re-read at AF + 3 s
	gdmConfirmSpacing = 3 * time.Second  // later starts >= previous start + 3 s
	gdmConfirmWindow  = 15 * time.Second // no re-read starts after AF + 15 s
	gdmWindowLinger   = 30 * time.Second // fragments are claimed this long after a job

	// gdmMinWriteBudget: no 0xAE is sent unless at least this much of the
	// caller's ctx is left: the ACK/0xAF wait plus the whole confirm
	// window (the new value shows ~10 s after the write, so a shorter
	// budget would mostly end unconfirmed). Too little left ->
	// internal/timeout, accepted "no", nothing sent.
	gdmMinWriteBudget = gdmAEReplyWait + gdmConfirmWindow
)

// MaxControlJobs is how many jobs one control session runs at once; more
// wait in its queue. A request runs one job at a time and a camera takes
// one request at a time, so this bounds the cameras served in parallel.
// gwell-proxy admits at most 16 control connections at once
// (controlMaxConns), so 16 never makes an admitted request wait for
// another camera's job; a test there keeps the two in step. Every active
// job may have a read in flight, so the reassembler's caps (gdm_wire.go)
// are sized from it.
const MaxControlJobs = 16

// Job states (gdmJob.st).
const (
	gdmJobPending int32 = iota
	gdmJobSentAE
	gdmJobAbandoned
)

type gdmPhase int

const (
	gdmPhaseRead    gdmPhase = iota // get, or a set's read-first
	gdmPhaseWrite                   // 0xAE sent, waiting for ACK + 0xAF
	gdmPhaseConfirm                 // re-reading until the target shows
)

type gdmRead struct {
	active   bool
	sq       uint32
	acked    bool
	start    time.Time
	deadline time.Time
}

type gdmJob struct {
	req ControlRequest
	res chan ControlResult // cap 1; the session never blocks on it
	st  atomic.Int32

	// Set by the caller before the job is queued. With hasDst false the
	// job addresses env.dstTID/env.exact.
	opt      ControlOptions
	deadline time.Time // the caller ctx's deadline; zero if none
	hasDst   bool
	dst      uint64
	exact    bool

	// Session goroutine only.
	phase      gdmPhase
	rd         gdmRead
	lastValid  int64 // -1 until a valid read
	before     int64
	target     int64
	aeSq       uint32
	msgID      uint32
	aeAcked    bool
	aeDeadline time.Time
	nextReadAt time.Time
	confirmEnd time.Time
}

// gdmEnv is what the session hands the controller once streaming. The
// functions are only called on the session goroutine.
type gdmEnv struct {
	send      func([]byte)
	nextSqnum func() uint32
	sessKey   *RC5Key
	pwdKey    *RC5Key
	routingID uint64
	termID    uint64
	dstTID    uint64
	exact     bool
}

type gdmControl struct {
	now      func() time.Time
	jobs     chan *gdmJob // cap MaxControlJobs
	done     chan struct{}
	doneOnce sync.Once

	ready    atomic.Bool // armed and streaming
	disabled atomic.Bool // a panic was recovered
	shut     atomic.Bool // session ended

	// Session goroutine only.
	armed      bool
	env        gdmEnv
	active     []*gdmJob // at most MaxControlJobs, in start order
	lastJobEnd time.Time
	sentAEEver bool
	reasm      *gdmReassembler
}

func newGDMControl(now func() time.Time) *gdmControl {
	return &gdmControl{
		now:   now,
		jobs:  make(chan *gdmJob, MaxControlJobs),
		done:  make(chan struct{}),
		reasm: gdmNewReassembler(),
	}
}

// selectTargetDevice keeps initInfo's choice (the first device whose
// Name equals name, else devices[0]) and reports whether that choice is
// exact: name set and exactly one device carries it. A set is refused
// for a session whose device came from the fallback.
func selectTargetDevice(devs []DeviceInfo, name string) (DeviceInfo, bool) {
	if len(devs) == 0 {
		return DeviceInfo{}, false
	}
	target := devs[0]
	matches := 0
	if name != "" {
		for _, d := range devs {
			if d.Name == name {
				if matches == 0 {
					target = d
				}
				matches++
			}
		}
	}
	return target, name != "" && matches == 1
}

// ---------------------------------------------------------------------
// Session-facing API
// ---------------------------------------------------------------------

// usable reports armed && !disabled && !shut.
func (c *gdmControl) usable() bool {
	return c != nil && c.ready.Load() && !c.disabled.Load() && !c.shut.Load()
}

func gdmFail(req ControlRequest, err, detail string) ControlResult {
	r := ControlResult{Err: err, Detail: detail, Raw: -1, BeforeRaw: -1, Target: -1}
	if req.Op == OpSet {
		r.Accepted = "no"
	}
	return r
}

func gdmValidate(req ControlRequest) string {
	if req.Op != OpGet && req.Op != OpSet {
		return "bad-op"
	}
	if req.Lens != LensBoth && req.Lens != LensPan && req.Lens != LensFixed {
		return "bad-lens"
	}
	if req.Op == OpSet && req.Mode > 2 {
		return "bad-mode"
	}
	return ""
}

func (c *gdmControl) control(ctx context.Context, req ControlRequest) ControlResult {
	return c.controlJob(ctx, req, func(*gdmJob) {})
}

// controlJob is control with a hook that fills the job's caller-side
// fields (options, destination) before it is queued.
func (c *gdmControl) controlJob(ctx context.Context, req ControlRequest, fill func(*gdmJob)) ControlResult {
	switch {
	case c == nil:
		return gdmFail(req, "not-streaming", "connecting")
	case c.shut.Load():
		return gdmFail(req, "session-lost", "shutdown")
	case c.disabled.Load():
		return gdmFail(req, "not-streaming", "control-disabled")
	case !c.ready.Load():
		return gdmFail(req, "not-streaming", "connecting")
	}
	if d := gdmValidate(req); d != "" {
		return gdmFail(req, "bad-request", d)
	}
	job := &gdmJob{req: req, res: make(chan ControlResult, 1), lastValid: -1, before: -1, target: -1}
	job.deadline, _ = ctx.Deadline()
	fill(job)
	select {
	case c.jobs <- job:
	case <-c.done:
		return gdmFail(req, "session-lost", "before-write")
	case <-ctx.Done():
		return gdmFail(req, "internal", "timeout")
	}
	select {
	case r := <-job.res:
		return r
	case <-c.done:
		return c.lost(job)
	case <-ctx.Done():
		return c.giveUp(job, "internal", "timeout")
	}
}

// lost answers a job whose session ended: a result already posted wins;
// otherwise before-write unless the 0xAE went out.
func (c *gdmControl) lost(job *gdmJob) ControlResult {
	select {
	case r := <-job.res:
		return r
	default:
	}
	return c.giveUp(job, "session-lost", "")
}

// giveUp abandons job. If the session had not sent the 0xAE yet it never
// will (accepted "no"); if it had, the outcome is unknown.
func (c *gdmControl) giveUp(job *gdmJob, err, detail string) ControlResult {
	select {
	case r := <-job.res:
		return r
	default:
	}
	sent := !job.st.CompareAndSwap(gdmJobPending, gdmJobAbandoned) && job.st.Load() == gdmJobSentAE
	if sent {
		select {
		case r := <-job.res:
			return r
		default:
		}
	}
	if detail == "" {
		detail = "before-write"
		if sent {
			detail = "after-write"
		}
	}
	r := gdmFail(job.req, err, detail)
	if sent {
		// The session wrote j.before and j.target before its CAS to
		// gdmJobSentAE and never writes them again; observing that state
		// orders these reads.
		r.Accepted, r.Target, r.BeforeRaw = "unknown", int(job.target), int(job.before)
	}
	return r
}

// ---------------------------------------------------------------------
// Session goroutine side
// ---------------------------------------------------------------------

// arm is called once, right after the control session's handshake.
func (c *gdmControl) arm(env gdmEnv) {
	if c == nil || c.armed || c.shut.Load() {
		return
	}
	c.env = env
	c.armed = true
	c.ready.Store(true)
}

// shutdown fails the active and queued jobs and closes done. Called on
// the control session's read-loop goroutine as it exits.
func (c *gdmControl) shutdown() {
	if c == nil {
		return
	}
	c.shut.Store(true)
	c.ready.Store(false)
	for _, j := range c.takeActive() {
		detail, acc := "before-write", "no"
		if j.st.Load() == gdmJobSentAE {
			detail, acc = "after-write", "unknown"
		}
		r := gdmFail(j.req, "session-lost", detail)
		if j.req.Op == OpSet {
			r.Accepted = acc
			if acc == "unknown" {
				r.Target, r.BeforeRaw = int(j.target), int(j.before)
			}
		}
		c.post(j, r)
	}
	for {
		select {
		case j := <-c.jobs:
			c.post(j, gdmFail(j.req, "session-lost", "before-write"))
			continue
		default:
		}
		break
	}
	c.doneOnce.Do(func() { close(c.done) })
}

// takeActive empties the active set and returns what it held.
func (c *gdmControl) takeActive() []*gdmJob {
	js := c.active
	c.active = nil
	return js
}

// remove drops j from the active set (no-op if it is not there).
func (c *gdmControl) remove(j *gdmJob) {
	for i, a := range c.active {
		if a == j {
			n := len(c.active) - 1
			copy(c.active[i:], c.active[i+1:])
			c.active[n] = nil
			c.active = c.active[:n]
			return
		}
	}
}

func (c *gdmControl) post(j *gdmJob, r ControlResult) {
	select {
	case j.res <- r:
	default:
	}
}

// recoverPanic turns a panic in control code into "control disabled"
// for the rest of the session, failing every active job with
// internal/panic (which job panicked is not known, and the shared state
// may be inconsistent). Streaming carries on.
func (c *gdmControl) recoverPanic() {
	if p := recover(); p != nil {
		c.disabled.Store(true)
		for _, j := range c.takeActive() {
			r := gdmFail(j.req, "internal", "panic")
			if j.req.Op == OpSet && j.st.Load() == gdmJobSentAE {
				r.Accepted, r.Target, r.BeforeRaw = "unknown", int(j.target), int(j.before)
			}
			c.post(j, r)
		}
	}
}

// tick is called once per read-loop iteration (at least every ~50 ms).
// The idle path does no allocation and no clock read.
func (c *gdmControl) tick() {
	if c == nil || !c.armed {
		return
	}
	if len(c.active) == 0 && len(c.jobs) == 0 && c.reasm.empty() {
		return
	}
	defer c.recoverPanic()
	if c.disabled.Load() {
		for {
			select {
			case j := <-c.jobs:
				c.post(j, gdmFail(j.req, "not-streaming", "control-disabled"))
				continue
			default:
			}
			return
		}
	}
	now := c.now()
	if !c.reasm.empty() {
		c.reasm.expire(now)
	}
admit:
	for len(c.active) < MaxControlJobs {
		select {
		case j := <-c.jobs:
			c.start(j, now)
		default:
			break admit
		}
	}
	c.advanceAll(now)
}

func (c *gdmControl) windowActive(now time.Time) bool {
	return len(c.active) > 0 || (!c.lastJobEnd.IsZero() && now.Sub(c.lastJobEnd) < gdmWindowLinger)
}

// wants reports whether a datagram from the P2P server belongs to the
// control path. It only reads the plaintext header bytes.
func (c *gdmControl) wants(b []byte) bool {
	if c == nil || !c.armed || !c.ready.Load() || c.disabled.Load() || len(b) < gdmHdrLen {
		return false
	}
	switch b[0] {
	case gdmProtoFrag:
		return b[1] == gdmFragTypeData && c.windowActive(c.now())
	case gdmProtoRouted, gdmProtoPlain:
		flags := gdmU32(b[20:24])
		switch b[1] {
		case gdmSubRead, gdmSubWrite:
			return flags&gdmFlagAck != 0
		case gdmSubResp, gdmSubWriteResp:
			return true
		}
	}
	return false
}

// onDatagram handles one datagram that wants() claimed.
func (c *gdmControl) onDatagram(b []byte) {
	if c == nil || !c.armed {
		return
	}
	defer c.recoverPanic()
	if len(b) < gdmHdrLen || int(gdmU16(b[2:4])) >= gdmMaxDatagram {
		return
	}
	d := append([]byte(nil), b...) // the caller reuses its buffer
	now := c.now()
	switch d[0] {
	case gdmProtoFrag:
		c.onFragment(d, now)
	case gdmProtoRouted:
		if int(gdmU16(d[2:4])) == len(d) {
			c.onFrame(d, now)
		}
	}
	// 0x7F is claimed (so it does not reach the video path) but dropped.
	c.advanceAll(now)
}

func (c *gdmControl) onFragment(d []byte, now time.Time) {
	h, payload, err := gdmDecodeFragment(d)
	if err != nil {
		return
	}
	// ACK every valid fragment, duplicates included, before reassembly.
	c.env.send(gdmBuildFragAck(h, gdmRandKey16()))
	frame, _ := c.reasm.add(h, payload, now)
	if frame == nil || frame[0] != gdmProtoRouted || int(gdmU16(frame[2:4])) != len(frame) {
		return
	}
	c.onFrame(frame, now)
}

// onFrame processes one whole encrypted 0x7E frame (decrypted in place;
// f is always a private copy).
func (c *gdmControl) onFrame(f []byte, now time.Time) {
	if len(f) < gdmHdrLen {
		return
	}
	flags := gdmU32(f[20:24])
	if gdmEncMode(flags) != gdmEncModeMode {
		return
	}
	chkOK := DecryptFrameMode2(f, c.env.sessKey, c.env.pwdKey)
	if gdmU64(f[4:12]) != c.env.routingID {
		return
	}
	if flags&gdmFlagResp == 0 && !chkOK {
		return
	}
	sub := f[1]
	ownSq := gdmU32(f[12:16])

	// Incoming ACK for one of our frames: [12:16] is the sqnum of the
	// frame it acknowledges. Never ACK an ACK.
	if flags&gdmFlagAck != 0 {
		if len(f) < 28 {
			return
		}
		code := gdmU16(f[26:28])
		switch sub {
		case gdmSubRead:
			if j := c.readBySq(ownSq); j != nil {
				if code != 0 {
					c.readDone(j, now, -1, "b7-ack-code")
					return
				}
				j.rd.acked = true
			}
		case gdmSubWrite:
			if j := c.writeBySq(ownSq); j != nil {
				if code != 0 {
					r := c.failResult(j, "ack-code", "ae-ack", "no")
					r.Code = int(code)
					c.finish(j, now, r)
					return
				}
				j.aeAcked = true
			}
		}
		return
	}

	// ACK before matching, duplicates included, but only 0xB8, and 0xAF
	// once this session has sent a 0xAE.
	if gdmAckRequired(flags) && (sub == gdmSubResp || (sub == gdmSubWriteResp && c.sentAEEver)) {
		c.env.send(gdmBuildBitAck(sub, c.env.routingID, ownSq, 0, c.env.sessKey, c.env.pwdKey))
	}
	if flags&gdmFlagResp == 0 {
		return
	}
	// A reply is matched on the echoed request sqnum [16:20], not [12:16].
	reqSq := gdmU32(f[16:20])
	switch sub {
	case gdmSubWriteResp:
		if j := c.writeBySq(reqSq); j != nil {
			c.onAF(j, f, now)
		}
	case gdmSubResp:
		if j := c.readBySq(reqSq); j != nil {
			c.onB8(j, f, now)
		}
	}
}

// readBySq is the active job whose in-flight 0xB7 carried sq, or nil.
func (c *gdmControl) readBySq(sq uint32) *gdmJob {
	for _, j := range c.active {
		if j.rd.active && j.rd.sq == sq {
			return j
		}
	}
	return nil
}

// writeBySq is the active job waiting on the 0xAE that carried sq, or nil.
func (c *gdmControl) writeBySq(sq uint32) *gdmJob {
	for _, j := range c.active {
		if j.phase == gdmPhaseWrite && j.aeSq == sq {
			return j
		}
	}
	return nil
}

// onB8 handles the 0xB8 that answers j's in-flight read.
func (c *gdmControl) onB8(j *gdmJob, f []byte, now time.Time) {
	uf, err := gdmUnzipFrame(f)
	if err != nil {
		c.readDone(j, now, -1, "reply-decode")
		return
	}
	resp, err := gdmParseResp(uf)
	if err != nil {
		c.readDone(j, now, -1, "reply-decode")
		return
	}
	if resp.Err != 0 {
		c.readDone(j, now, -1, "reply-err")
		return
	}
	root, err := gdmDecodeJSON(resp.JSON)
	if err != nil {
		c.readDone(j, now, -1, "reply-decode")
		return
	}
	nv := gdmExtractNV(root)
	switch {
	case !nv.NVMPresent:
		c.readDone(j, now, -1, "value-missing")
	case !nv.NVMIsInt || !gdmValidNightView(nv.NVM):
		c.readDone(j, now, -1, "value-invalid")
	default:
		c.readDone(j, now, nv.NVM, "")
	}
}

// onAF handles the 0xAF that answers j's 0xAE (native matches a reply by
// [16:20] == request sqnum and sub+1).
func (c *gdmControl) onAF(j *gdmJob, f []byte, now time.Time) {
	uf, err := gdmUnzipFrame(f)
	if err != nil {
		return // ends as no-af if nothing better arrives
	}
	r, err := gdmParseWriteResp(uf)
	if err != nil {
		return
	}
	if !gdmWriteErrOK(r.Err) {
		res := c.failResult(j, "af-error", "af-err", "no")
		res.Code = int(r.Err)
		c.finish(j, now, res)
		return
	}
	if r.MsgID != j.msgID {
		// The 0xAF matched our sqnum with an OK err_code, so the camera
		// very likely applied the write; only the msg_id echo differs.
		// "unknown" keeps the caller's write-pending hold in force.
		c.finish(j, now, c.failResult(j, "msg-id-mismatch", "af-msg-id", "unknown"))
		return
	}
	if j.opt.WriteOnly {
		c.finish(j, now, ControlResult{
			Raw: -1, BeforeRaw: int(j.before), Target: int(j.target), Accepted: "yes",
			Changed: j.target != j.before,
		})
		return
	}
	j.phase = gdmPhaseConfirm
	j.nextReadAt = now.Add(gdmConfirmDelay)
	j.confirmEnd = now.Add(gdmConfirmWindow)
}

// start admits j, runs the guards in order and sends its first 0xB7.
func (c *gdmControl) start(j *gdmJob, now time.Time) {
	if j.st.Load() == gdmJobAbandoned {
		return // its caller already answered; send nothing
	}
	c.active = append(c.active, j)
	if !j.hasDst {
		j.dst, j.exact = c.env.dstTID, c.env.exact
	}
	switch {
	case !j.exact:
		c.finish(j, now, c.failResult(j, "device-not-exact", "fallback-device", "no"))
		return
	case c.env.routingID == 0:
		c.finish(j, now, c.failResult(j, "missing-id", "routing-id", "no"))
		return
	case c.env.termID == 0:
		c.finish(j, now, c.failResult(j, "missing-id", "term-id", "no"))
		return
	case j.dst == 0:
		c.finish(j, now, c.failResult(j, "missing-id", "device-id", "no"))
		return
	case j.req.Op == OpSet && j.req.Mode > 2:
		c.finish(j, now, c.failResult(j, "bad-request", "bad-mode", "no"))
		return
	}
	j.phase = gdmPhaseRead
	wait := gdmReadWait
	if j.opt.ReadWait > 0 {
		wait = j.opt.ReadWait
	}
	c.sendRead(j, now, wait)
}

// sendRead sends j's 0xB7 at once (every active job may have one in
// flight). wait is counted from the send.
func (c *gdmControl) sendRead(j *gdmJob, now time.Time, wait time.Duration) {
	sq := c.env.nextSqnum()
	req, err := gdmBuildReadReq(c.env.routingID, sq, j.dst, gdmLeafProWritable, c.env.sessKey, c.env.pwdKey)
	if err != nil {
		c.finish(j, now, c.failResult(j, "internal", "panic", ""))
		return
	}
	j.rd = gdmRead{active: true, sq: sq, start: now, deadline: now.Add(wait)}
	c.env.send(req)
}

// advanceAll applies the timestamp-driven transitions to every active
// job. It walks the set backwards: advancing a job can only remove that
// job, which leaves the entries still to visit in place.
func (c *gdmControl) advanceAll(now time.Time) {
	for i := len(c.active) - 1; i >= 0; i-- {
		if i < len(c.active) {
			c.advance(c.active[i], now)
		}
	}
}

// advance applies the timestamp-driven transitions to one active job.
func (c *gdmControl) advance(j *gdmJob, now time.Time) {
	if j.st.Load() == gdmJobAbandoned {
		// Only possible before the 0xAE: the caller has its answer. A reply
		// to its read, if one comes, then matches no job and is dropped.
		c.remove(j)
		c.lastJobEnd = now
		return
	}
	switch j.phase {
	case gdmPhaseRead, gdmPhaseConfirm:
		if j.rd.active && !now.Before(j.rd.deadline) {
			detail := "no-b7-ack"
			if j.rd.acked {
				detail = "no-reply"
			}
			c.readDone(j, now, -1, detail)
			return
		}
		if j.phase == gdmPhaseConfirm && !j.rd.active {
			if now.After(j.confirmEnd) || j.nextReadAt.After(j.confirmEnd) {
				c.finish(j, now, c.failResult(j, "unconfirmed", "value-not-seen", "yes"))
				return
			}
			if !now.Before(j.nextReadAt) {
				c.sendRead(j, now, gdmConfirmWait)
			}
		}
	case gdmPhaseWrite:
		if !now.Before(j.aeDeadline) {
			detail := "no-ae-ack"
			if j.aeAcked {
				detail = "no-af"
			}
			c.finish(j, now, c.failResult(j, "write-unanswered", detail, "unknown"))
		}
	}
}

// readDone ends the in-flight read with a valid value (v >= 0) or a
// failure detail.
func (c *gdmControl) readDone(j *gdmJob, now time.Time, v int64, detail string) {
	start := j.rd.start
	j.rd = gdmRead{}
	if detail == "" {
		j.lastValid = v
	}
	switch j.phase {
	case gdmPhaseRead:
		if detail != "" {
			c.finish(j, now, c.failResult(j, "read-failed", detail, "no"))
			return
		}
		if j.req.Op == OpGet {
			c.finish(j, now, ControlResult{Raw: int(v), BeforeRaw: -1, Target: -1})
			return
		}
		c.write(j, now, v)
	case gdmPhaseConfirm:
		if detail == "" && v == j.target {
			c.finish(j, now, ControlResult{
				Raw: int(v), BeforeRaw: int(j.before), Target: int(j.target), Accepted: "yes",
				Changed: j.target != j.before, Confirmed: true,
			})
			return
		}
		next := start.Add(gdmConfirmSpacing)
		if now.After(next) {
			next = now
		}
		j.nextReadAt = next
		if next.After(j.confirmEnd) {
			c.finish(j, now, c.failResult(j, "unconfirmed", "value-not-seen", "yes"))
		}
	}
}

// gdmTarget applies socket contract 1.4.
func gdmTarget(before int64, lens ControlLens, mode uint8) int64 {
	m := int64(mode)
	switch lens {
	case LensPan:
		return (before &^ 0x00ff) | m
	case LensFixed:
		return (before &^ 0xff00) | m<<8
	}
	return m | m<<8
}

// write sends the job's one and only 0xAE.
func (c *gdmControl) write(j *gdmJob, now time.Time, before int64) {
	// Send nothing that cannot be confirmed. Wall clock, as ctx is.
	if !j.deadline.IsZero() && time.Until(j.deadline) < gdmMinWriteBudget {
		c.finish(j, now, c.failResult(j, "internal", "timeout", "no"))
		return
	}
	j.before = before
	j.target = gdmTarget(before, j.req.Lens, j.req.Mode)
	if !gdmValidNightView(j.target) {
		c.finish(j, now, c.failResult(j, "internal", "panic", "no"))
		return
	}
	sq := c.env.nextSqnum()
	j.msgID = gdmNewMsgID()
	req, err := gdmBuildNightViewWriteReq(c.env.routingID, sq, c.env.termID, j.msgID, j.dst, j.target, c.env.sessKey, c.env.pwdKey)
	if err != nil {
		c.finish(j, now, c.failResult(j, "internal", "panic", "no"))
		return
	}
	// Commit point: from here the caller can no longer abandon the job.
	if !j.st.CompareAndSwap(gdmJobPending, gdmJobSentAE) {
		c.remove(j)
		c.lastJobEnd = now
		return
	}
	j.aeSq = sq
	j.phase = gdmPhaseWrite
	j.aeDeadline = now.Add(gdmAEReplyWait)
	c.sentAEEver = true
	c.env.send(req) // a failed send is not retried
}

// failResult carries the last valid read (if any) as Raw. accepted is
// used for sets only.
func (c *gdmControl) failResult(j *gdmJob, err, detail, accepted string) ControlResult {
	r := ControlResult{Err: err, Detail: detail, Raw: -1, BeforeRaw: -1, Target: -1}
	if j.lastValid >= 0 {
		r.Raw = int(j.lastValid)
	}
	if j.st.Load() == gdmJobSentAE {
		r.Target, r.BeforeRaw = int(j.target), int(j.before)
	}
	if j.req.Op == OpSet {
		r.Accepted = accepted
		if r.Accepted == "" {
			r.Accepted = "no"
			if j.st.Load() == gdmJobSentAE {
				r.Accepted = "unknown"
			}
		}
	}
	return r
}

func (c *gdmControl) finish(j *gdmJob, now time.Time, r ControlResult) {
	c.remove(j)
	c.lastJobEnd = now
	c.post(j, r)
}
