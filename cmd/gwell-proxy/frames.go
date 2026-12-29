package main

// frame is one H.264 access unit or one audio frame, ready for the muxer.
type frame struct {
	data  []byte // Annex B, 4-byte start codes, an AUD first; or ADTS or G.711
	pts   int64  // 90 kHz
	key   bool   // IDR with SPS and PPS in the unit: a reader can start here
	audio bool
	sound tsAudio // on a video frame: the sound that the camera sends
}

// audNAL is an access unit delimiter for any picture type.
var audNAL = []byte{0x09, 0xf0}

// auBuilder groups the NAL units that the nalEscaper writes into access
// units. Each one gets the pts that was set when its first NAL unit came.
// The escaper writes whole NAL units with 4-byte start codes, so each Write
// holds whole units.
//
// A unit is complete when the next one starts: at an AUD, SEI, SPS or
// PPS after a slice, or at a slice with first_mb_in_slice 0. An IDR that
// comes without SPS and PPS gets the last ones seen, so a new reader
// can start at any IDR.
//
// Make one builder per P2P session.
type auBuilder struct {
	emit func(frame)
	pts  int64 // of the NAL units that come next

	nals     [][]byte // NAL units of the open access unit, no start codes
	start    int64    // pts of the open access unit
	hasSlice bool

	sps, pps []byte
}

func (b *auBuilder) Write(p []byte) (int, error) {
	start, scLen := findStartCode(p, 0)
	for start >= 0 {
		from := start + scLen
		next, nextLen := findStartCode(p, from)
		end := next
		if next < 0 {
			end = len(p)
		}
		if end > from {
			b.add(p[from:end])
		}
		start, scLen = next, nextLen
	}
	return len(p), nil
}

func (b *auBuilder) add(nal []byte) {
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
		b.start = b.pts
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

// flush emits the open access unit: one AUD first (the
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
	b.emit(frame{data: au, pts: b.start, key: key})
}

func appendNALUnit(b, nal []byte) []byte {
	return append(append(b, 0, 0, 0, 1), nal...)
}
