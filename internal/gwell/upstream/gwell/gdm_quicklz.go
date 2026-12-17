// quicklz.go: a stateless QuickLZ 1.5.0 level-2 decompressor.
//
// The Gwell library (libiotp2pav.so) zips GUTES payloads with QuickLZ
// 1.5.0, COMPRESSION_LEVEL 2, MEMORY_SAFE, and a freshly zeroed state
// for every frame (gute_frm_unzip@00154584.c:22), so no history carries
// across frames and a stateless decoder is equivalent.
//
// Followed from the decompile FUN_00188f08@00188f08.c (decompress core):
//   - long match length is the raw byte src[2] with NO +2 (the
//     short form is ((fetch>>2)&7)+2);
//   - a match source must lie in [0, dst-3];
//   - the literal fast path runs while dst < size-11; the tail is
//     byte-by-byte literals, skipping a 4-byte cword when it runs out;
//   - hash positions are inserted up to dst-3 after literals and up to
//     dst-matchlen after a match.
package gwell

import (
	"encoding/binary"
	"errors"
)

const (
	gdmQLZHashValues = 2048
	gdmQLZPointers   = 4
	gdmQLZMaxOut     = 0x8000 // a GUTES payload never exceeds the frame limit
)

var errGDMQLZ = errors.New("quicklz: malformed stream")

// bitlut is the stock literal-run table (DAT_00126838 in the binary).
var gdmQLZBitlut = [16]uint32{4, 0, 1, 0, 2, 0, 1, 0, 3, 0, 1, 0, 2, 0, 1, 0}

func gdmQLZSizeHeader(src []byte) int {
	if len(src) > 0 && src[0]&2 != 0 {
		return 9
	}
	return 3
}

// gdmQLZSizes returns (compressed size incl. header, decompressed size).
func gdmQLZSizes(src []byte) (int, int, error) {
	if len(src) < 3 {
		return 0, 0, errGDMQLZ
	}
	if src[0]&2 != 0 {
		if len(src) < 9 {
			return 0, 0, errGDMQLZ
		}
		return int(binary.LittleEndian.Uint32(src[1:5])), int(binary.LittleEndian.Uint32(src[5:9])), nil
	}
	return int(src[1]), int(src[2]), nil
}

func gdmQLZHash3(b []byte, p int) uint32 {
	x := uint32(b[p]) | uint32(b[p+1])<<8 | uint32(b[p+2])<<16
	return ((x >> 9) ^ (x >> 13) ^ x) & (gdmQLZHashValues - 1)
}

// gdmQLZDecompress decodes one QuickLZ block. src must be exactly the
// block (len(src) == compressed size from the header).
func gdmQLZDecompress(src []byte) ([]byte, error) {
	csize, dsize, err := gdmQLZSizes(src)
	if err != nil {
		return nil, err
	}
	hdr := gdmQLZSizeHeader(src)
	if csize != len(src) || csize < hdr || dsize <= 0 || dsize > gdmQLZMaxOut {
		return nil, errGDMQLZ
	}
	if src[0]&1 == 0 { // stored
		if csize-hdr != dsize {
			return nil, errGDMQLZ
		}
		out := make([]byte, dsize)
		copy(out, src[hdr:])
		return out, nil
	}

	dst := make([]byte, dsize)
	var table [gdmQLZHashValues][gdmQLZPointers]int
	for i := range table {
		for j := range table[i] {
			table[i][j] = -1
		}
	}
	var counter [gdmQLZHashValues]uint8

	s := hdr
	d := 0
	lastSrc := csize - 1
	lastDst := dsize - 1
	lastMatchStart := lastDst - 6 - 4 // UNCONDITIONAL_MATCHLEN + UNCOMPRESSED_END
	lastHashed := -1
	cword := uint32(1)

	upto := func(max int) {
		for lastHashed < max {
			lastHashed++
			h := gdmQLZHash3(dst, lastHashed)
			c := counter[h]
			table[h][c&(gdmQLZPointers-1)] = lastHashed
			counter[h] = c + 1
		}
	}

	for {
		if cword == 1 {
			if s+3 > lastSrc {
				return nil, errGDMQLZ
			}
			cword = binary.LittleEndian.Uint32(src[s:])
			s += 4
		}
		if s+3 > lastSrc {
			return nil, errGDMQLZ
		}
		fetch := binary.LittleEndian.Uint32(src[s:])

		if cword&1 == 1 {
			cword >>= 1
			off := table[(fetch>>5)&0x7ff][fetch&3]
			var ml int
			if fetch&0x1c != 0 {
				ml = int((fetch>>2)&7) + 2
				s += 2
			} else {
				ml = int(src[s+2])
				s += 3
			}
			if off < 0 || off > d-3 {
				return nil, errGDMQLZ
			}
			if ml > lastDst-d-3 {
				return nil, errGDMQLZ
			}
			for i := 0; i < ml; i++ {
				dst[d+i] = dst[off+i]
			}
			d += ml
			upto(d - ml)
			lastHashed = d - 1
			continue
		}

		if d < lastMatchStart {
			n := int(gdmQLZBitlut[cword&0xf])
			copy(dst[d:d+4], src[s:s+4])
			cword >>= uint(n)
			d += n
			s += n
			upto(d - 3)
			continue
		}

		for d <= lastDst {
			if cword == 1 {
				s += 4
				cword = 1 << 31
			}
			if s > lastSrc {
				return nil, errGDMQLZ
			}
			dst[d] = src[s]
			d++
			s++
			cword >>= 1
		}
		return dst, nil
	}
}
