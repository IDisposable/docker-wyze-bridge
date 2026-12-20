package main

import (
	"time"
)

// frame is one H.264 access unit, ready for the muxer.
type frame struct {
	au  []byte // Annex B, 4-byte start codes, an AUD first
	pts int64  // 90 kHz
	key bool   // IDR with SPS and PPS in the unit: a reader can start here
}

// audNAL is an access unit delimiter for any picture type.
var audNAL = []byte{0x09, 0xf0}

// auBuilder groups the NAL units that the nalEscaper writes into access
// units and stamps each one with the pacer. The escaper writes whole
// NAL units with 4-byte start codes, so each Write holds whole units.
//
// A unit is complete when the next one starts: at an AUD, SEI, SPS or
// PPS after a slice, or at a slice with first_mb_in_slice 0. An IDR that
// comes without SPS and PPS gets the last ones seen, so a new reader
// can start at any IDR.
//
// Make one builder per P2P session; the pacer is shared, so the clock
// stays monotonic for readers that stay across a reconnect.
type auBuilder struct {
	pacer *pacer
	now   func() time.Time
	emit  func(frame)

	nals     [][]byte // NAL units of the open access unit, no start codes
	at       time.Time
	hasSlice bool

	sps, pps []byte
}

func newAUBuilder(p *pacer, now func() time.Time, emit func(frame)) *auBuilder {
	return &auBuilder{pacer: p, now: now, emit: emit}
}

func (b *auBuilder) Write(p []byte) (int, error) {
	at := b.now()
	start, scLen := findStartCode(p, 0)
	for start >= 0 {
		from := start + scLen
		next, nextLen := findStartCode(p, from)
		end := next
		if next < 0 {
			end = len(p)
		}
		if end > from {
			b.add(p[from:end], at)
		}
		start, scLen = next, nextLen
	}
	return len(p), nil
}

func (b *auBuilder) add(nal []byte, at time.Time) {
	t := nal[0] & 0x1f
	slice := t >= 1 && t <= 5
	if b.hasSlice {
		switch {
		case t == 6, t == 7, t == 8, t == 9:
			b.flush()
		case slice && len(nal) > 1 && nal[1]&0x80 != 0: // first_mb_in_slice == 0
			b.flush()
		}
	}
	if len(b.nals) == 0 {
		b.at = at
	}
	b.nals = append(b.nals, append([]byte(nil), nal...))
	b.hasSlice = b.hasSlice || slice
	switch t {
	case 7:
		b.sps = b.nals[len(b.nals)-1]
	case 8:
		b.pps = b.nals[len(b.nals)-1]
	}
}

// flush stamps and emits the open access unit: one AUD first (the
// camera's or a new one), then for an IDR any missing SPS and PPS,
// then the other units in order.
func (b *auBuilder) flush() {
	nals := b.nals
	b.nals, b.hasSlice = nil, false

	aud := audNAL
	var idr, sps, pps bool
	size := 0
	for _, n := range nals {
		switch n[0] & 0x1f {
		case 5:
			idr = true
		case 7:
			sps = true
		case 8:
			pps = true
		case 9:
			aud = n
		}
		size += 4 + len(n)
	}

	au := make([]byte, 0, 4+len(aud)+size+8+len(b.sps)+len(b.pps))
	au = appendNALUnit(au, aud)
	if idr && !sps && b.sps != nil {
		au = appendNALUnit(au, b.sps)
	}
	if idr && !pps && b.pps != nil {
		au = appendNALUnit(au, b.pps)
	}
	for _, n := range nals {
		if n[0]&0x1f != 9 {
			au = appendNALUnit(au, n)
		}
	}

	key := idr && (sps || b.sps != nil) && (pps || b.pps != nil)
	b.emit(frame{au: au, pts: b.pacer.stamp(b.at), key: key})
}

func appendNALUnit(b, nal []byte) []byte {
	return append(append(b, 0, 0, 0, 1), nal...)
}

// pacer turns the arrival times of frames into a steady 90 kHz clock.
// Gwell frames carry no timestamps and arrive in bursts (a backlog at
// session start, then jitter of a frame or two), and players stall on
// arrival-time stamps. The pacer steps by the measured frame interval:
// the mean over the last pacerWindow arrivals, taken only after
// pacerWarmup so the start-up backlog is not counted. A slow correction
// keeps the clock at a fixed lead over real time, so a small error in
// the rate does not add latency over hours. A gap longer than
// pacerResync (a reconnect) moves the clock forward by the gap and
// measures again.
type pacer struct {
	nominal int64 // ticks per frame before the rate is known

	n       int
	started time.Time // start of the current measurement
	lastAt  time.Time
	pts     int64

	ring     [pacerWindow]time.Time
	ringN    int
	ringPos  int
	anchored bool
	anchor   int64 // lead (pts minus real time) when warmup ended
}

const (
	pacerWindow    = 64
	pacerMinSample = 16
	pacerWarmup    = 2 * time.Second
	pacerResync    = 2 * time.Second
	pacerMinStep   = 90000 / 60
	pacerMaxStep   = 90000 / 5
	pacerPull      = 256 // fraction of the lead error corrected per frame
)

func newPacer(fps int) *pacer {
	return &pacer{nominal: int64(90000 / fps)}
}

func ticks(d time.Duration) int64 { return int64(d) * 90000 / int64(time.Second) }

// stamp returns the PTS for a frame that arrived at at.
func (p *pacer) stamp(at time.Time) int64 {
	if p.n == 0 {
		p.n = 1
		p.started, p.lastAt = at, at
		return p.pts
	}
	p.n++
	gap := at.Sub(p.lastAt)
	p.lastAt = at
	if gap > pacerResync {
		p.pts += ticks(gap)
		p.started = at
		p.ringN, p.ringPos, p.anchored = 0, 0, false
		return p.pts
	}

	step := p.nominal
	if at.Sub(p.started) >= pacerWarmup {
		p.ring[p.ringPos] = at
		p.ringPos = (p.ringPos + 1) % pacerWindow
		if p.ringN < pacerWindow {
			p.ringN++
		}
		if p.ringN >= pacerMinSample {
			oldest := p.ring[(p.ringPos-p.ringN+pacerWindow)%pacerWindow]
			step = ticks(at.Sub(oldest)) / int64(p.ringN-1)
		}
		lead := p.pts + step - ticks(at.Sub(p.started))
		if !p.anchored {
			p.anchor, p.anchored = lead, true
		}
		step += (p.anchor - lead) / pacerPull
	}
	p.pts += min(max(step, pacerMinStep), pacerMaxStep)
	return p.pts
}
