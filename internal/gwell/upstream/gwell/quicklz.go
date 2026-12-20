package gwell

import (
	"encoding/binary"
	"errors"
)

// QuickLZ 1.5.0, compression level 2, memory-safe decode. The Gwell
// library zips a GUTES payload with a new zero state for each frame, so
// no history carries between frames.
const (
	qlzHashValues = 2048
	qlzPointers   = 4
	qlzMinOffset  = 2
	qlzUncondLen  = 6
	qlzUncompEnd  = 4
	qlzMaxOut     = 0x8000
)

var errQLZ = errors.New("quicklz: bad block")

// qlzBitlut is the literal-run length for the low 4 bits of a control
// word.
var qlzBitlut = [16]int{4, 0, 1, 0, 2, 0, 1, 0, 3, 0, 1, 0, 2, 0, 1, 0}

// qlzSizes reads a block header: the header length, the compressed size
// (header included) and the decompressed size.
func qlzSizes(src []byte) (hdr, csize, dsize int, err error) {
	if len(src) < 3 {
		return 0, 0, 0, errQLZ
	}
	if src[0]&2 != 0 {
		if len(src) < 9 {
			return 0, 0, 0, errQLZ
		}
		return 9, int(binary.LittleEndian.Uint32(src[1:])), int(binary.LittleEndian.Uint32(src[5:])), nil
	}
	return 3, int(src[1]), int(src[2]), nil
}

func qlzHash(b []byte, p int) int {
	x := uint32(b[p]) | uint32(b[p+1])<<8 | uint32(b[p+2])<<16
	return int(((x >> 9) ^ (x >> 13) ^ x) & (qlzHashValues - 1))
}

// qlzDecompress decodes one block. src must be the whole block.
func qlzDecompress(src []byte) ([]byte, error) {
	hdr, csize, dsize, err := qlzSizes(src)
	if err != nil {
		return nil, err
	}
	if csize != len(src) || csize < hdr || dsize <= 0 || dsize > qlzMaxOut {
		return nil, errQLZ
	}
	if src[0]&1 == 0 {
		if csize-hdr != dsize {
			return nil, errQLZ
		}
		return append([]byte(nil), src[hdr:]...), nil
	}

	dst := make([]byte, dsize)
	var table [qlzHashValues][qlzPointers]int32
	var counter [qlzHashValues]uint8
	lastSrc := csize - 1
	lastDst := dsize - 1
	lastMatchStart := lastDst - qlzUncondLen - qlzUncompEnd
	lastHashed := -1
	hashUpTo := func(max int) {
		for lastHashed < max {
			lastHashed++
			h := qlzHash(dst, lastHashed)
			table[h][counter[h]&(qlzPointers-1)] = int32(lastHashed) + 1
			counter[h]++
		}
	}

	s, d := hdr, 0
	cword := uint32(1)
	for {
		if cword == 1 {
			if s+3 > lastSrc {
				return nil, errQLZ
			}
			cword = binary.LittleEndian.Uint32(src[s:])
			s += 4
		}
		if s+3 > lastSrc {
			return nil, errQLZ
		}
		fetch := binary.LittleEndian.Uint32(src[s:])

		if cword&1 == 1 {
			cword >>= 1
			// Table entries are position+1, so 0 is an empty slot.
			off := int(table[(fetch>>5)&0x7ff][fetch&3]) - 1
			var n int
			if fetch&0x1c != 0 {
				n = int((fetch>>2)&7) + 2
				s += 2
			} else {
				n = int(src[s+2])
				s += 3
			}
			if off < 0 || off > d-qlzMinOffset-1 || n > lastDst-d-qlzUncompEnd+1 {
				return nil, errQLZ
			}
			for i := range n {
				dst[d+i] = dst[off+i]
			}
			d += n
			hashUpTo(d - n)
			lastHashed = d - 1
			continue
		}

		if d < lastMatchStart {
			n := qlzBitlut[cword&0xf]
			copy(dst[d:d+4], src[s:s+4])
			cword >>= uint(n)
			d += n
			s += n
			hashUpTo(d - 3)
			continue
		}

		for d <= lastDst {
			if cword == 1 {
				s += 4
				cword = 1 << 31
			}
			if s > lastSrc {
				return nil, errQLZ
			}
			dst[d] = src[s]
			d++
			s++
			cword >>= 1
		}
		return dst, nil
	}
}
