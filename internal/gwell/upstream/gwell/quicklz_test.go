package gwell

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"strings"
	"testing"
)

// qlzCompress is a level-2 encoder for tests. It keeps the hash table
// the way the decoder fills it, so every match it emits is one the
// decoder can find.
func qlzCompress(data []byte) []byte {
	type token struct {
		match bool
		code  []byte
	}
	var toks []token
	var table [qlzHashValues][qlzPointers]int32
	var counter [qlzHashValues]uint8
	lastHashed := -1
	hashUpTo := func(max int) {
		for lastHashed < max {
			lastHashed++
			h := qlzHash(data, lastHashed)
			table[h][counter[h]&(qlzPointers-1)] = int32(lastHashed) + 1
			counter[h]++
		}
	}
	lastDst := len(data) - 1
	lastMatchStart := lastDst - qlzUncondLen - qlzUncompEnd
	for d := 0; d < len(data); {
		if d < lastMatchStart {
			h := qlzHash(data, d)
			bestK, bestN := -1, 0
			for k := range qlzPointers {
				off := int(table[h][k]) - 1
				if off < 0 || off > d-qlzMinOffset-1 {
					continue
				}
				n := 0
				for n < 255 && n <= lastDst-d-qlzUncompEnd && data[off+n] == data[d+n] {
					n++
				}
				if n > lastDst-d-qlzUncompEnd+1 {
					n = lastDst - d - qlzUncompEnd + 1
				}
				if n >= 3 && n > bestN {
					bestK, bestN = k, n
				}
			}
			if bestK >= 0 {
				var code []byte
				if bestN <= 9 {
					c := uint16(bestK) | uint16(bestN-2)<<2 | uint16(h)<<5
					code = binary.LittleEndian.AppendUint16(nil, c)
				} else {
					c := uint16(bestK) | uint16(h)<<5
					code = append(binary.LittleEndian.AppendUint16(nil, c), byte(bestN))
				}
				toks = append(toks, token{true, code})
				d += bestN
				hashUpTo(d - bestN)
				lastHashed = d - 1
				continue
			}
		}
		toks = append(toks, token{false, []byte{data[d]}})
		d++
		if d <= lastMatchStart {
			hashUpTo(d - 3)
		}
	}

	var body []byte
	for i := 0; i < len(toks); i += 31 {
		end := min(i+31, len(toks))
		cword := uint32(1) << 31
		for j := i; j < end; j++ {
			if toks[j].match {
				cword |= 1 << (j - i)
			}
		}
		body = binary.LittleEndian.AppendUint32(body, cword)
		for j := i; j < end; j++ {
			body = append(body, toks[j].code...)
		}
	}
	// The decoder reads 4 bytes past the last token.
	body = append(body, 0, 0, 0, 0)
	out := []byte{0x03}
	out = binary.LittleEndian.AppendUint32(out, uint32(9+len(body)))
	out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	return append(out, body...)
}

func TestQLZRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	random := make([]byte, 3000)
	rng.Read(random)
	low := make([]byte, 5000)
	for i := range low {
		low[i] = "abcab"[rng.Intn(5)]
	}
	cases := map[string][]byte{
		"text":   []byte(strings.Repeat(`{"videoSetting":{"setVal":{"nightViewMode":514}},"light":{}}`, 40)),
		"random": random,
		"low":    low,
		"runs":   bytes.Repeat([]byte{7}, 4000),
		"short":  []byte("abcdabcdabcdabcdWXYZ"),
		"tiny":   []byte("ab"),
	}
	for name, data := range cases {
		z := qlzCompress(data)
		got, err := qlzDecompress(z)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("%s: round trip differs", name)
		}
		if name == "text" && len(z) >= len(data)/4 {
			t.Errorf("text: %d bytes from %d, matches not used", len(z), len(data))
		}
	}
}

// A hand-built block: 4 literals, a short match of 8 at position 0, then
// the 12-byte literal tail.
func TestQLZShortMatchVector(t *testing.T) {
	h := qlzHash([]byte("abc"), 0)
	code := binary.LittleEndian.AppendUint16(nil, uint16(h<<5|6<<2))
	body := binary.LittleEndian.AppendUint32(nil, 1<<4|1<<31)
	body = append(body, "abcd"...)
	body = append(body, code...)
	body = append(body, "WXYZ12345678"...)
	src := append([]byte{0x01, byte(3 + len(body)), 24}, body...)
	got, err := qlzDecompress(src)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "abcdabcdabcdWXYZ12345678" {
		t.Fatalf("got %q", got)
	}
}

func TestQLZStored(t *testing.T) {
	got, err := qlzDecompress([]byte{0x02, 14, 0, 0, 0, 5, 0, 0, 0, 'h', 'e', 'l', 'l', 'o'})
	if err != nil || string(got) != "hello" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestQLZRejectsBadBlocks(t *testing.T) {
	// A match into an empty hash slot.
	body := binary.LittleEndian.AppendUint32(nil, 1|1<<31)
	body = append(body, 0x78, 0x19)
	body = append(body, "abcdefghijklmnop"...)
	if _, err := qlzDecompress(append([]byte{0x01, byte(3 + len(body)), 24}, body...)); err == nil {
		t.Error("dangling match accepted")
	}
	if _, err := qlzDecompress([]byte{0x01, 30, 24, 0, 0}); err == nil {
		t.Error("short block accepted")
	}
	z := qlzCompress([]byte(strings.Repeat("abcdefgh", 50)))
	if _, err := qlzDecompress(z[:len(z)-6]); err == nil {
		t.Error("truncated block accepted")
	}
}
