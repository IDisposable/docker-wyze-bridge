package main

import (
	"encoding/binary"
	"io"
)

// MPEG-TS layout for one program with H.264 and optional sound (ISO/IEC 13818-1).
const (
	tsPacketSize = 188
	tsPIDPAT     = 0x0000
	tsPIDPMT     = 0x1000
	tsPIDVideo   = 0x0100
	tsPIDAudio   = 0x0101
	tsProgram    = 1
	tsStreamH264 = 0x1b
	tsStreamAAC  = 0x0f // AAC with ADTS headers
	tsStreamPCMA = 0x90 // G.711: the private types that go2rtc reads
	tsStreamPCMU = 0x91
	tsVideoID    = 0xe0 // PES stream_id of the first video stream
	tsAudioID    = 0xc0 // and of the first audio stream

	// tsPCRLead is how far the PTS runs ahead of the PCR, in 90 kHz
	// ticks: the decoder buffer delay a demuxer expects.
	tsPCRLead = 9000
)

// tsAudio is the audio stream of the program. The zero value is none.
type tsAudio struct {
	streamType byte
	rate       uint32 // sample rate of G.711; AAC has it in each frame
}

func (a tsAudio) on() bool { return a.streamType != 0 }

// tsMuxer writes H.264 access units and audio frames as an MPEG-TS stream. Each call
// writes whole 188-byte packets in one Write. One muxer per output:
// the continuity counters belong to the stream.
type tsMuxer struct {
	w     io.Writer
	audio tsAudio
	cc    map[uint16]byte
	buf   []byte
}

func newTSMuxer(w io.Writer) *tsMuxer {
	return &tsMuxer{w: w, cc: map[uint16]byte{}}
}

// WritePAT writes the PAT alone. A reader that has no PMT yet still waits for
// one, so this keeps it connected until the streams are known.
func (m *tsMuxer) WritePAT() error {
	m.buf = m.buf[:0]
	m.appendSection(tsPIDPAT, patSection())
	_, err := m.w.Write(m.buf)
	return err
}

// WriteTables writes the PAT and the PMT.
func (m *tsMuxer) WriteTables() error {
	m.buf = m.buf[:0]
	m.appendSection(tsPIDPAT, patSection())
	m.appendSection(tsPIDPMT, pmtSection(m.audio))
	_, err := m.w.Write(m.buf)
	return err
}

// WriteFrame writes one access unit (Annex B) as one PES packet with
// pts (90 kHz). A key frame also sets random_access_indicator.
func (m *tsMuxer) WriteFrame(au []byte, pts int64, key bool) error {
	return m.writePES(tsPIDVideo, tsVideoID, adaptationPCR(pts-tsPCRLead, key), pts, au)
}

// WriteAudio writes one audio frame as one PES packet with pts (90 kHz).
func (m *tsMuxer) WriteAudio(data []byte, pts int64) error {
	return m.writePES(tsPIDAudio, tsAudioID, nil, pts, data)
}

// writePES writes data as one PES packet. af goes in its first TS packet.
func (m *tsMuxer) writePES(pid uint16, streamID byte, af []byte, pts int64, data []byte) error {
	pes := appendPESHeader(make([]byte, 0, 14+len(data)), streamID, pts, len(data))
	pes = append(pes, data...)

	m.buf = m.buf[:0]
	for first := true; len(pes) > 0; first = false {
		n := m.appendPacket(pid, first, af, pes)
		pes, af = pes[n:], nil
	}
	_, err := m.w.Write(m.buf)
	return err
}

// appendPacket appends one TS packet carrying af (the adaptation field
// body, may be nil) and as much of payload as fits, and returns how
// many payload bytes it took. A short payload is padded with stuffing
// in the adaptation field.
func (m *tsMuxer) appendPacket(pid uint16, start bool, af, payload []byte) int {
	room := tsPacketSize - 4
	if af != nil {
		room -= 1 + len(af)
	}
	n := min(len(payload), room)
	stuff := room - n
	if stuff > 0 && af == nil {
		// The adaptation field length byte is itself one byte of stuffing.
		af = []byte{}
		stuff--
	}

	b1 := byte(pid>>8) & 0x1f
	if start {
		b1 |= 0x40
	}
	ctl := byte(0x10) // payload only
	if af != nil {
		ctl = 0x30 // adaptation field and payload
	}
	cc := m.cc[pid]
	m.cc[pid] = (cc + 1) & 0x0f
	m.buf = append(m.buf, 0x47, b1, byte(pid), ctl|cc)

	if af != nil {
		afLen := len(af) + stuff
		m.buf = append(m.buf, byte(afLen))
		if afLen > 0 {
			if len(af) == 0 {
				m.buf = append(m.buf, 0x00) // flags: none
				stuff--
			} else {
				m.buf = append(m.buf, af...)
			}
			for range stuff {
				m.buf = append(m.buf, 0xff)
			}
		}
	}
	m.buf = append(m.buf, payload[:n]...)
	return n
}

// appendSection appends a PSI section (from table_id to CRC) in one
// packet with a zero pointer field.
func (m *tsMuxer) appendSection(pid uint16, section []byte) {
	p := make([]byte, 0, 1+len(section))
	p = append(p, 0x00) // pointer field
	p = append(p, section...)
	// PSI pads with 0xff after the section, not with adaptation stuffing.
	for len(p) < tsPacketSize-4 {
		p = append(p, 0xff)
	}
	m.appendPacket(pid, true, nil, p)
}

func patSection() []byte {
	s := []byte{
		0x00,       // table_id: PAT
		0xb0, 0x0d, // section_syntax_indicator, section_length 13
		0x00, 0x01, // transport_stream_id
		0xc1,       // version 0, current_next_indicator
		0x00, 0x00, // section_number, last_section_number
		byte(tsProgram >> 8), byte(tsProgram),
		0xe0 | byte(tsPIDPMT>>8), byte(tsPIDPMT & 0xff),
	}
	return appendCRC(s)
}

func pmtSection(audio tsAudio) []byte {
	s := []byte{
		0x02,       // table_id: PMT
		0xb0, 0x12, // section_syntax_indicator, section_length 18 without audio
		byte(tsProgram >> 8), byte(tsProgram),
		0xc1,       // version 0, current_next_indicator
		0x00, 0x00, // section_number, last_section_number
		0xe0 | byte(tsPIDVideo>>8), byte(tsPIDVideo & 0xff), // PCR_PID
		0xf0, 0x00, // program_info_length 0
		tsStreamH264,
		0xe0 | byte(tsPIDVideo>>8), byte(tsPIDVideo & 0xff),
		0xf0, 0x00, // ES_info_length 0
	}
	if audio.on() {
		info := audioDescriptor(audio)
		s = append(s, audio.streamType, 0xe0|byte(tsPIDAudio>>8), byte(tsPIDAudio&0xff), 0xf0, byte(len(info)))
		s = append(s, info...)
		s[2] += 5 + byte(len(info))
	}
	return appendCRC(s)
}

// audioDescriptor is the registration descriptor from which our go2rtc reads
// the sample rate of G.711.
func audioDescriptor(a tsAudio) []byte {
	if a.rate == 0 {
		return nil
	}
	return binary.BigEndian.AppendUint32([]byte{0x05, 8, 'G', '7', '1', '1'}, a.rate)
}

// appendPESHeader appends a PES header with a PTS. The length
// field is 0 (unbounded) when the packet is too large for 16 bits.
func appendPESHeader(b []byte, streamID byte, pts int64, payload int) []byte {
	const optional = 3 + 5 // flags, header length, PTS
	length := optional + payload
	if length > 0xffff {
		length = 0
	}
	b = append(b, 0x00, 0x00, 0x01, streamID, byte(length>>8), byte(length))
	b = append(b,
		0x84, // marker '10', data_alignment_indicator
		0x80, // PTS only
		5,    // PES_header_data_length
	)
	return appendTimestamp(b, 0x2, pts)
}

// appendTimestamp appends a 33-bit PTS or DTS with its 4-bit prefix.
func appendTimestamp(b []byte, prefix byte, ts int64) []byte {
	ts &= 1<<33 - 1
	return append(b,
		prefix<<4|byte(ts>>29)&0x0e|1,
		byte(ts>>22),
		byte(ts>>14)|1,
		byte(ts>>7),
		byte(ts<<1)|1,
	)
}

// adaptationPCR is an adaptation field body (flags and PCR) for the
// first packet of a PES.
func adaptationPCR(pcr int64, key bool) []byte {
	if pcr < 0 {
		pcr = 0
	}
	pcr &= 1<<33 - 1
	flags := byte(0x10) // PCR_flag
	if key {
		flags |= 0x40 // random_access_indicator
	}
	return []byte{
		flags,
		byte(pcr >> 25),
		byte(pcr >> 17),
		byte(pcr >> 9),
		byte(pcr >> 1),
		byte(pcr<<7) | 0x7e, // reserved bits, extension high bit 0
		0x00,                // extension low bits
	}
}

// appendCRC appends the MPEG-2 CRC-32 of s.
func appendCRC(s []byte) []byte {
	c := crc32MPEG2(s)
	return append(s, byte(c>>24), byte(c>>16), byte(c>>8), byte(c))
}

var crcTable = func() (t [256]uint32) {
	for i := range t {
		c := uint32(i) << 24
		for range 8 {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04c11db7
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return t
}()

// crc32MPEG2 is CRC-32/MPEG-2: polynomial 0x04c11db7, not reflected,
// initial value 0xffffffff, no final XOR.
func crc32MPEG2(b []byte) uint32 {
	c := uint32(0xffffffff)
	for _, v := range b {
		c = c<<8 ^ crcTable[byte(c>>24)^v]
	}
	return c
}
