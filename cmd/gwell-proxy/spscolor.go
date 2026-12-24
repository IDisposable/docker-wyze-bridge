package main

import (
	"bytes"
	"errors"
	"slices"
)

// fixSPSColor returns the SPS NAL unit with valid color fields.
//
// The Cam Pan Duo (GW_DUO) sends 4:2:0 video with colour_primaries,
// transfer_characteristics and matrix_coefficients set to 0. Matrix 0 is
// GBR, which H.264 permits for 4:4:4 only, and 0 is reserved for the other
// two. Chrome on macOS follows the matrix and shows green and magenta.
// Each 0 becomes 1 (BT.709). An SPS with other values, with no color
// fields, or that does not parse comes back unchanged.
//
// racketier found the fault and the correction (#177).
func fixSPSColor(nal []byte) []byte {
	raw := unescapeNAL(nal)
	pos, chroma, err := spsColorPos(raw)
	if err != nil || pos < 0 || chroma == 3 {
		return nal
	}
	const matrix = 2 // index of matrix_coefficients
	at := func(i int) *bitReader { return &bitReader{b: raw, pos: pos + 8*i} }
	if at(matrix).bits(8) != 0 {
		return nal
	}
	out := bytes.Clone(raw)
	for i := range 3 {
		if at(i).bits(8) == 0 {
			last := pos + 8*i + 7 // the lowest bit of the field
			out[last/8] |= 0x80 >> (last % 8)
		}
	}
	return escapeNAL(out)
}

// escapeNAL adds emulation prevention bytes to raw, which has none.
func escapeNAL(raw []byte) []byte {
	out := make([]byte, 0, len(raw)+4)
	zeros := 0
	for _, c := range raw {
		if zeros >= 2 && c <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, c)
	}
	return out
}

// unescapeNAL returns nal without its emulation prevention bytes.
func unescapeNAL(nal []byte) []byte {
	out := make([]byte, 0, len(nal))
	zeros := 0
	for _, c := range nal {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, c)
	}
	return out
}

var errShortSPS = errors.New("SPS too short")

// highProfiles have the chroma and scaling fields in the SPS (H.264
// 7.3.2.1.1).
var highProfiles = []uint32{100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135}

// spsColorPos returns the bit position of colour_primaries in an unescaped
// SPS NAL unit, or -1 when the SPS has no color fields, and
// chroma_format_idc.
func spsColorPos(sps []byte) (pos int, chroma uint32, err error) {
	r := &bitReader{b: sps, pos: 8} // after the NAL header
	profile := r.bits(8)
	r.bits(16) // constraint flags, level_idc
	r.ue()     // seq_parameter_set_id
	chroma = 1
	if slices.Contains(highProfiles, profile) {
		if chroma = r.ue(); chroma == 3 {
			r.bits(1) // separate_colour_plane_flag
		}
		r.ue()    // bit_depth_luma_minus8
		r.ue()    // bit_depth_chroma_minus8
		r.bits(1) // qpprime_y_zero_transform_bypass_flag
		if r.bits(1) == 1 {
			lists := 8
			if chroma == 3 {
				lists = 12
			}
			for i := range lists {
				if r.bits(1) == 0 {
					continue
				}
				size := 16
				if i >= 6 {
					size = 64
				}
				r.skipScalingList(size)
			}
		}
	}
	r.ue() // log2_max_frame_num_minus4
	switch r.ue() {
	case 0:
		r.ue() // log2_max_pic_order_cnt_lsb_minus4
	case 1:
		r.bits(1) // delta_pic_order_always_zero_flag
		r.ue()    // offset_for_non_ref_pic
		r.ue()    // offset_for_top_to_bottom_field
		for n := r.ue(); n > 0 && !r.short; n-- {
			r.ue() // offset_for_ref_frame
		}
	}
	r.ue()              // max_num_ref_frames
	r.bits(1)           // gaps_in_frame_num_value_allowed_flag
	r.ue()              // pic_width_in_mbs_minus1
	r.ue()              // pic_height_in_map_units_minus1
	if r.bits(1) == 0 { // frame_mbs_only_flag
		r.bits(1) // mb_adaptive_frame_field_flag
	}
	r.bits(1)           // direct_8x8_inference_flag
	if r.bits(1) == 1 { // frame_cropping_flag
		for range 4 {
			r.ue()
		}
	}
	pos = -1
	if r.bits(1) == 1 { // vui_parameters_present_flag
		if r.bits(1) == 1 && r.bits(8) == 255 { // aspect_ratio_idc Extended_SAR
			r.bits(32)
		}
		if r.bits(1) == 1 { // overscan_info_present_flag
			r.bits(1)
		}
		if r.bits(1) == 1 { // video_signal_type_present_flag
			r.bits(4)           // video_format, video_full_range_flag
			if r.bits(1) == 1 { // colour_description_present_flag
				pos = r.pos
				r.bits(24)
			}
		}
	}
	if r.short {
		return -1, chroma, errShortSPS
	}
	return pos, chroma, nil
}

// bitReader reads bits from b, the highest bit of a byte first. After the
// end it returns 0 and sets short.
type bitReader struct {
	b     []byte
	pos   int
	short bool
}

func (r *bitReader) bits(n int) uint32 {
	var v uint32
	for range n {
		v <<= 1
		if r.pos >= len(r.b)*8 {
			r.short = true
			continue
		}
		v |= uint32(r.b[r.pos/8]>>(7-r.pos%8)) & 1
		r.pos++
	}
	return v
}

// ue reads an Exp-Golomb code. A signed code has the same length, so it
// also skips one.
func (r *bitReader) ue() uint32 {
	zeros := 0
	for r.bits(1) == 0 {
		if zeros++; zeros > 31 || r.short {
			r.short = true
			return 0
		}
	}
	return 1<<zeros - 1 + r.bits(zeros)
}

func (r *bitReader) se() int {
	v := int(r.ue())
	if v%2 == 0 {
		return -v / 2
	}
	return (v + 1) / 2
}

// skipScalingList skips one scaling_list (H.264 7.3.2.1.1.1).
func (r *bitReader) skipScalingList(size int) {
	last, next := 8, 8
	for range size {
		if next != 0 {
			next = (last + r.se() + 256) % 256
		}
		if next != 0 {
			last = next
		}
	}
}
