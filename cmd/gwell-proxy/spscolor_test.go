package main

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The SPS units are from x264, with the color fields set by ffmpeg's
// h264_metadata filter.
func TestFixSPSColor(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"high 2304x2592, all 0",
			"67640033acd9402400516c05a800000302000003000200000300501e30632c",
			"67640033acd9402400516c05a808080a000003000200000300501e30632c"},
		{"main 1080p, all 0",
			"674d403dd900780227e5c05a8000002000000300200000fa01e1008490",
			"674d403dd900780227e5c05a808080a000000300200000fa01e1008490"},
		{"scaling lists and interlaced, all 0",
			"67640016acd940a063f3e02d40000010000003001000000301e1f1429960",
			"67640016acd940a063f3e02d40404050000003001000000301e1f1429960"},
		{"primaries BT.2020, the others 0",
			"67640016acb201405ff2e02d42400010000003001000000301e0f162e480",
			"67640016acb201405ff2e02d42404050000003001000000301e0f162e480"},
		{"valid BT.2020",
			"67640016acb201405ff2e02d42440250000003001000000301e0f162e480", ""},
		{"no color fields",
			"6742c016d900a02ff9701688000003000800000300f078b17240", ""},
		{"RGB 4:4:4",
			"67f40016919640280bfe27016a0000030080000003008000000f078b1724", ""},
		{"cut off", "67640033acd940", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := unhex(t, tt.in)
			want := in
			if tt.want != "" {
				want = unhex(t, tt.want)
			}
			if got := fixSPSColor(in); !bytes.Equal(got, want) {
				t.Errorf("got  %x\nwant %x", got, want)
			}
		})
	}
}

// Cut and damaged units must not panic or loop.
func TestFixSPSColorDamaged(t *testing.T) {
	sps := unhex(t, "67640016acd940a063f3e02d40000010000003001000000301e1f1429960")
	for i := range sps {
		fixSPSColor(sps[:i])
		for bit := range 8 {
			b := bytes.Clone(sps)
			b[i] ^= 1 << bit
			fixSPSColor(b)
		}
	}
}

func TestEscaperFixesSPSColor(t *testing.T) {
	sps := unhex(t, "67640033acd9402400516c05a800000302000003000200000300501e30632c")
	want := unhex(t, "67640033acd9402400516c05a808080a000003000200000300501e30632c")
	in := append([]byte{0, 0, 0, 1}, sps...)
	in = append(in, 0, 0, 0, 1, 0x68, 0xee, 0x3c, 0x80, 0, 0, 0, 1, 0x65, 0x88, 0x84, 0, 0, 0, 1)
	nals := nalUnits(escapeAll(t, in, 5))
	if len(nals) != 3 || !bytes.Equal(nals[0], want) {
		t.Fatalf("got %x", nals)
	}
}
