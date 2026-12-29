package main

import (
	"bytes"
	"testing"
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
	return &auBuilder{emit: l.emit}, l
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
		if got := nalTypes(l.frames[i].data); !bytes.Equal(got, w) {
			t.Errorf("frame %d types = %v, want %v", i, got, w)
		}
	}
	if !l.frames[0].key || l.frames[1].key {
		t.Errorf("key = %v, %v, want true, false", l.frames[0].key, l.frames[1].key)
	}
	if !bytes.Contains(l.frames[2].data, tAUD) {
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
	if got := nalTypes(idr.data); !bytes.Equal(got, []byte{9, 7, 8, 5}) {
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
	if got := nalTypes(l.frames[0].data); !bytes.Equal(got, []byte{9, 7, 8, 5}) {
		t.Errorf("frame changed with the input buffer: %v", got)
	}
}
