package main

import (
	"bytes"
	"testing"
	"time"
)

// nalTypes lists the NAL unit types of an Annex B access unit.
func nalTypes(au []byte) []byte {
	var out []byte
	start, n := findStartCode(au, 0)
	for start >= 0 {
		if from := start + n; from < len(au) {
			out = append(out, au[from]&0x1f)
		}
		start, n = findStartCode(au, start+n)
	}
	return out
}

func annexB(nals ...[]byte) []byte {
	var b []byte
	for _, n := range nals {
		b = appendNALUnit(b, n)
	}
	return b
}

var (
	tSPS   = []byte{0x67, 0x64, 0x00, 0x28}
	tPPS   = []byte{0x68, 0xee, 0x3c}
	tIDR   = []byte{0x65, 0x88, 0x84}       // first_mb_in_slice 0
	tP     = []byte{0x41, 0x9a, 0x02}       // first_mb_in_slice 0
	tPCont = []byte{0x41, 0x40, 0x10, 0x20} // first_mb_in_slice != 0
	tAUD   = []byte{0x09, 0x30}
	tSEI   = []byte{0x06, 0x05, 0x01}
)

type frameLog struct{ frames []frame }

func (l *frameLog) emit(f frame) { l.frames = append(l.frames, f) }

func newTestBuilder() (*auBuilder, *frameLog) {
	l := &frameLog{}
	return newAUBuilder(newPacer(15), time.Now, l.emit), l
}

func TestAUBuilder_SplitsOnNextUnit(t *testing.T) {
	b, l := newTestBuilder()
	_, _ = b.Write(annexB(tSPS, tPPS, tIDR))
	_, _ = b.Write(annexB(tP))
	_, _ = b.Write(annexB(tAUD, tP, tPCont))
	_, _ = b.Write(annexB(tSEI, tP))

	want := [][]byte{
		{9, 7, 8, 5},
		{9, 1},
		{9, 1, 1}, // the camera's AUD, and both slices of one picture
	}
	if len(l.frames) != len(want) {
		t.Fatalf("frames = %d, want %d", len(l.frames), len(want))
	}
	for i, w := range want {
		if got := nalTypes(l.frames[i].au); !bytes.Equal(got, w) {
			t.Errorf("frame %d types = %v, want %v", i, got, w)
		}
	}
	if !l.frames[0].key || l.frames[1].key {
		t.Errorf("key = %v, %v, want true, false", l.frames[0].key, l.frames[1].key)
	}
	if !bytes.Contains(l.frames[2].au, tAUD) {
		t.Error("the camera's AUD was replaced")
	}
}

func TestAUBuilder_IDRGetsLastParams(t *testing.T) {
	b, l := newTestBuilder()
	_, _ = b.Write(annexB(tSPS, tPPS, tIDR, tP))
	_, _ = b.Write(annexB(tIDR, tP))

	if len(l.frames) != 3 {
		t.Fatalf("frames = %d, want 3", len(l.frames))
	}
	idr := l.frames[2]
	if got := nalTypes(idr.au); !bytes.Equal(got, []byte{9, 7, 8, 5}) {
		t.Errorf("second IDR types = %v, want [9 7 8 5]", got)
	}
	if !idr.key {
		t.Error("second IDR is not a key frame")
	}
}

func TestAUBuilder_IDRWithoutParamsIsNoKey(t *testing.T) {
	b, l := newTestBuilder()
	_, _ = b.Write(annexB(tIDR, tP))
	if len(l.frames) != 1 || l.frames[0].key {
		t.Fatalf("frames = %+v, want one non-key frame", l.frames)
	}
}

func TestAUBuilder_CopiesInput(t *testing.T) {
	b, l := newTestBuilder()
	in := annexB(tSPS, tPPS, tIDR, tP)
	_, _ = b.Write(in)
	for i := range in {
		in[i] = 0xaa
	}
	if got := nalTypes(l.frames[0].au); !bytes.Equal(got, []byte{9, 7, 8, 5}) {
		t.Errorf("frame changed with the input buffer: %v", got)
	}
}

// pace stamps n frames dt apart from at, with jitter(i) added to each
// arrival, and returns the stamps.
func pace(p *pacer, at time.Time, n int, dt time.Duration, jitter func(int) time.Duration) ([]int64, time.Time) {
	out := make([]int64, n)
	for i := range n {
		at = at.Add(dt)
		out[i] = p.stamp(at.Add(jitter(i)))
	}
	return out, at
}

func noJitter(int) time.Duration { return 0 }

func TestPacer_MeasuresRate(t *testing.T) {
	p := newPacer(15)
	start := time.Unix(1000, 0)
	// 19 fps with a frame of jitter, for 2 minutes.
	jitter := func(i int) time.Duration {
		return time.Duration((i*37)%11-5) * 10 * time.Millisecond
	}
	dt := time.Second / 19
	pts, _ := pace(p, start, 19*120, dt, jitter)

	for i := 1; i < len(pts); i++ {
		if pts[i] <= pts[i-1] {
			t.Fatalf("pts not increasing at %d: %d then %d", i, pts[i-1], pts[i])
		}
	}
	want := ticks(dt)
	last := pts[len(pts)-1] - pts[len(pts)-2]
	if d := last - want; d < -want/20 || d > want/20 {
		t.Errorf("step = %d ticks, want about %d", last, want)
	}
	// The clock holds its lead over real time: no drift.
	lead := func(i int) int64 { return pts[i] - ticks(time.Duration(i+1)*dt) }
	if d := lead(len(pts)-1) - lead(19*10); d < -9000 || d > 9000 {
		t.Errorf("lead moved %d ticks between 10 s and 120 s", d)
	}
}

func TestPacer_StartBacklogKeepsNominalSpacing(t *testing.T) {
	p := newPacer(15)
	start := time.Unix(1000, 0)
	// 27 frames in the first 30 ms, then 18 fps.
	burst, at := pace(p, start, 27, time.Millisecond, noJitter)
	for i := 1; i < len(burst); i++ {
		if d := burst[i] - burst[i-1]; d != 6000 {
			t.Fatalf("backlog step %d = %d, want 6000", i, d)
		}
	}
	steady, _ := pace(p, at, 18*60, time.Second/18, noJitter)
	last := steady[len(steady)-1] - steady[len(steady)-2]
	if want := ticks(time.Second / 18); last < want-want/20 || last > want+want/20 {
		t.Errorf("steady step = %d, want about %d", last, want)
	}
}

func TestPacer_GapMovesClockForward(t *testing.T) {
	p := newPacer(15)
	start := time.Unix(1000, 0)
	pts, at := pace(p, start, 60, time.Second/15, noJitter)
	before := pts[len(pts)-1]
	after := p.stamp(at.Add(10 * time.Second))
	if got := after - before; got != ticks(10*time.Second) {
		t.Errorf("gap step = %d, want %d", got, ticks(10*time.Second))
	}
}
