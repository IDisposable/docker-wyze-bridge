package main

import (
	"bytes"
	"testing"
)

// tsPacket is one parsed TS packet.
type tsPacket struct {
	pid     uint16
	start   bool
	cc      byte
	af      []byte // adaptation field body, nil when absent
	payload []byte
}

func parseTS(t *testing.T, b []byte) []tsPacket {
	t.Helper()
	if len(b)%tsPacketSize != 0 {
		t.Fatalf("stream is %d bytes, not whole packets", len(b))
	}
	var out []tsPacket
	for ; len(b) > 0; b = b[tsPacketSize:] {
		p := b[:tsPacketSize]
		if p[0] != 0x47 {
			t.Fatalf("sync byte %#x", p[0])
		}
		pk := tsPacket{
			pid:   uint16(p[1]&0x1f)<<8 | uint16(p[2]),
			start: p[1]&0x40 != 0,
			cc:    p[3] & 0x0f,
		}
		rest := p[4:]
		switch p[3] & 0x30 {
		case 0x10:
		case 0x30:
			n := int(rest[0])
			if n > len(rest)-1 {
				t.Fatalf("adaptation field length %d", n)
			}
			pk.af = rest[1 : 1+n]
			rest = rest[1+n:]
		default:
			t.Fatalf("adaptation_field_control %#x", p[3]&0x30)
		}
		pk.payload = rest
		out = append(out, pk)
	}
	return out
}

func readTimestamp(b []byte) int64 {
	return int64(b[0]>>1&0x07)<<30 | int64(b[1])<<22 | int64(b[2]>>1)<<15 | int64(b[3])<<7 | int64(b[4]>>1)
}

func readPCR(af []byte) int64 {
	return int64(af[1])<<25 | int64(af[2])<<17 | int64(af[3])<<9 | int64(af[4])<<1 | int64(af[5]>>7)
}

func TestCRC32MPEG2(t *testing.T) {
	// The check value of CRC-32/MPEG-2.
	if got := crc32MPEG2([]byte("123456789")); got != 0x0376e6e7 {
		t.Errorf("crc = %#x, want 0x0376e6e7", got)
	}
	// A section with its CRC appended checks to zero.
	if got := crc32MPEG2(patSection()); got != 0 {
		t.Errorf("PAT crc residue = %#x", got)
	}
	for _, audio := range []tsAudio{{}, {streamType: tsStreamAAC}, {streamType: tsStreamPCMU, rate: 16000}} {
		s := pmtSection(audio)
		if got := crc32MPEG2(s); got != 0 || int(s[2]) != len(s)-3 {
			t.Errorf("PMT with audio %+v: crc residue %#x, length %d of %d bytes", audio, got, s[2], len(s))
		}
	}
}

func TestWriteTables(t *testing.T) {
	var buf bytes.Buffer
	m := newTSMuxer(&buf)
	if err := m.WriteTables(); err != nil {
		t.Fatal(err)
	}
	pk := parseTS(t, buf.Bytes())
	if len(pk) != 2 || pk[0].pid != tsPIDPAT || pk[1].pid != tsPIDPMT {
		t.Fatalf("packets = %+v", pk)
	}
	pat := pk[0].payload
	if pat[0] != 0 || pat[1] != 0x00 {
		t.Fatalf("PAT pointer/table_id = %x", pat[:2])
	}
	if pmtPID := uint16(pat[11]&0x1f)<<8 | uint16(pat[12]); pmtPID != tsPIDPMT {
		t.Errorf("PAT maps program to PID %#x", pmtPID)
	}
	pmt := pk[1].payload[1:]
	if pmt[0] != 0x02 || pmt[12] != tsStreamH264 {
		t.Errorf("PMT = %x", pmt[:17])
	}
	if es := uint16(pmt[13]&0x1f)<<8 | uint16(pmt[14]); es != tsPIDVideo {
		t.Errorf("PMT video PID %#x", es)
	}

	// The second write continues the counters.
	buf.Reset()
	_ = m.WriteTables()
	pk = parseTS(t, buf.Bytes())
	if pk[0].cc != 1 || pk[1].cc != 1 {
		t.Errorf("cc = %d, %d, want 1, 1", pk[0].cc, pk[1].cc)
	}
}

func TestWriteFrame(t *testing.T) {
	for _, size := range []int{10, 183, 184 - 7 - 1 - 14, 1000, 70000} {
		au := make([]byte, size)
		for i := range au {
			au[i] = byte(i*7 + 3)
		}
		copy(au, []byte{0, 0, 0, 1, 0x65})

		var buf bytes.Buffer
		m := newTSMuxer(&buf)
		const pts = int64(1<<32 + 12345) // past 32 bits
		if err := m.WriteFrame(au, pts, true); err != nil {
			t.Fatal(err)
		}
		pk := parseTS(t, buf.Bytes())

		if !pk[0].start || pk[0].pid != tsPIDVideo {
			t.Fatalf("size %d: first packet %+v", size, pk[0])
		}
		af := pk[0].af
		if len(af) < 7 || af[0]&0x10 == 0 || af[0]&0x40 == 0 {
			t.Fatalf("size %d: adaptation field %x, want PCR and random access", size, af)
		}
		if got := readPCR(af); got != pts-tsPCRLead {
			t.Errorf("size %d: pcr = %d, want %d", size, got, pts-tsPCRLead)
		}

		var pes []byte
		for i, p := range pk {
			if p.pid != tsPIDVideo || p.start != (i == 0) || p.cc != byte(i)&0x0f {
				t.Fatalf("size %d: packet %d = pid %#x start %v cc %d", size, i, p.pid, p.start, p.cc)
			}
			pes = append(pes, p.payload...)
		}
		if !bytes.Equal(pes[:4], []byte{0, 0, 1, tsVideoID}) {
			t.Fatalf("size %d: PES start %x", size, pes[:4])
		}
		length := int(pes[4])<<8 | int(pes[5])
		if want := 8 + size; want <= 0xffff && length != want {
			t.Errorf("size %d: PES length %d, want %d", size, length, want)
		} else if want > 0xffff && length != 0 {
			t.Errorf("size %d: PES length %d, want 0", size, length)
		}
		if pes[7]&0xc0 != 0x80 || pes[8] != 5 {
			t.Fatalf("size %d: PES flags %x", size, pes[6:9])
		}
		if got := readTimestamp(pes[9:14]); got != pts&(1<<33-1) {
			t.Errorf("size %d: pts = %d, want %d", size, got, pts)
		}
		if !bytes.Equal(pes[14:], au) {
			t.Errorf("size %d: payload differs (%d bytes, want %d)", size, len(pes)-14, size)
		}
	}
}

func TestWriteFrameNoKey(t *testing.T) {
	var buf bytes.Buffer
	m := newTSMuxer(&buf)
	_ = m.WriteFrame([]byte{0, 0, 0, 1, 0x41, 1, 2, 3}, 90000, false)
	pk := parseTS(t, buf.Bytes())
	if pk[0].af[0]&0x40 != 0 {
		t.Error("random_access_indicator set on a non-key frame")
	}
}

func TestWriteAudio(t *testing.T) {
	var buf bytes.Buffer
	m := newTSMuxer(&buf)
	m.audio = tsAudio{streamType: tsStreamAAC}
	_ = m.WriteTables()
	pmt := parseTS(t, buf.Bytes())[1].payload[1:]
	if pmt[17] != tsStreamAAC || uint16(pmt[18]&0x1f)<<8|uint16(pmt[19]) != tsPIDAudio {
		t.Fatalf("PMT audio entry %x", pmt[17:22])
	}
	g711 := pmtSection(tsAudio{streamType: tsStreamPCMU, rate: 16000})
	if want := []byte{0xf0, 10, 5, 8, 'G', '7', '1', '1', 0, 0, 0x3e, 0x80}; g711[17] != tsStreamPCMU || !bytes.Equal(g711[20:len(g711)-4], want) {
		t.Errorf("PMT entry of G.711 %x", g711[17:])
	}

	buf.Reset()
	adts := adtsFrame(170)
	if err := m.WriteAudio(adts, 5760); err != nil {
		t.Fatal(err)
	}
	var pes []byte
	for i, p := range parseTS(t, buf.Bytes()) {
		if p.pid != tsPIDAudio || p.start != (i == 0) || len(p.af) > 0 && p.af[0] != 0 {
			t.Fatalf("packet %d: %+v", i, p)
		}
		pes = append(pes, p.payload...)
	}
	if !bytes.Equal(pes[:4], []byte{0, 0, 1, tsAudioID}) || readTimestamp(pes[9:14]) != 5760 || !bytes.Equal(pes[14:], adts) {
		t.Errorf("PES %x", pes)
	}
}
