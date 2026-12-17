package gwell

// Wire-format tests (pure, no I/O). Helpers here are shared with
// gdm_control_test.go.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Synthetic test values only: none of these are real IDs or keys.
const (
	tGDMRoutingID = uint64(0x1122334455667788)
	tGDMDevID     = uint64(0x0102030405060708)
	tGDMPeerID    = uint64(0x0A0B0C0D0E0F1011)
	tGDMTermID    = uint64(0x2122232425262728)
)

func gdmTestKeys() (*RC5Key, *RC5Key) {
	sk := make([]byte, 32)
	for i := range sk {
		sk[i] = byte(i*7 + 3)
	}
	return NewRC5Key(sk), NewPasswordKey()
}

// gdmBuildFragment builds a 0x70/0x01 datagram (test only; the session
// never sends data fragments).
func gdmBuildFragment(peerID uint64, sqnum uint32, origLen uint16, count, index uint8, optLAN bool, payload []byte, key uint16) []byte {
	d := make([]byte, gdmHdrLen+len(payload))
	d[0] = gdmProtoFrag
	d[1] = gdmFragTypeData
	binary.LittleEndian.PutUint16(d[2:4], uint16(len(d)))
	var plain [16]byte
	binary.LittleEndian.PutUint64(plain[0:8], peerID)
	binary.LittleEndian.PutUint32(plain[8:12], sqnum)
	binary.LittleEndian.PutUint16(plain[12:14], origLen)
	plain[14] = count & 0x7f
	if optLAN {
		plain[14] |= 0x80
	}
	plain[15] = index
	gdmEncodeFragHeader(d, plain, key)
	copy(d[gdmHdrLen:], payload)
	return d
}

func gdmSplit(frame []byte, size int) [][]byte {
	var out [][]byte
	for off := 0; off < len(frame); off += size {
		end := off + size
		if end > len(frame) {
			end = len(frame)
		}
		out = append(out, frame[off:end])
	}
	return out
}

// gdmEncryptRespMode2 encrypts like the sender does for a bit-21 frame:
// no chkval (the [16:20] word carries the request sqnum).
func gdmEncryptRespMode2(f []byte, sk, pk *RC5Key) {
	sk.EncryptBlock(f[12:20])
	end := 24 + GetEncryptDataLen(f)
	for off := 24; off+8 <= end; off += 8 {
		sk.EncryptBlock(f[off : off+8])
	}
	EncryptID(f, pk)
}

func gdmBuildB8Plain(reqSq uint32, js []byte) []byte {
	f := make([]byte, 40+len(js)+1)
	f[0], f[1] = 0x7E, 0xB8
	binary.LittleEndian.PutUint16(f[2:4], uint16(len(f)))
	binary.LittleEndian.PutUint64(f[4:12], tGDMRoutingID)
	binary.LittleEndian.PutUint32(f[12:16], 5000)
	binary.LittleEndian.PutUint32(f[16:20], reqSq)
	binary.LittleEndian.PutUint32(f[20:24], 2<<16|3<<18|gdmFlagResp)
	binary.LittleEndian.PutUint64(f[24:32], tGDMDevID)
	f[32] = 1
	binary.LittleEndian.PutUint16(f[38:40], uint16(len(js)))
	copy(f[40:], js)
	return f
}

// gdmZipStored turns a plain frame into a "zipped" frame whose payload
// is a QuickLZ STORED block (valid QuickLZ, exercises the unzip path).
func gdmZipStored(plain []byte) []byte {
	pl := plain[24:]
	q := make([]byte, 9+len(pl))
	q[0] = 0x02 // long header, stored
	binary.LittleEndian.PutUint32(q[1:5], uint32(len(q)))
	binary.LittleEndian.PutUint32(q[5:9], uint32(len(pl)))
	copy(q[9:], pl)
	f := append(append([]byte(nil), plain[:24]...), q...)
	binary.LittleEndian.PutUint16(f[2:4], uint16(len(f)))
	flags := gdmU32(f[20:24])&0xffff0000 | gdmFlagZip | uint32(len(pl))<<1
	binary.LittleEndian.PutUint32(f[20:24], flags)
	return f
}

// gdmAFPlain is a 56-byte 0xAF reply (bit 21, send-type 1).
func gdmAFPlain(reqSq, msgID uint32, errCode uint16) []byte {
	f := make([]byte, 56)
	f[0], f[1] = 0x7E, 0xAF
	binary.LittleEndian.PutUint16(f[2:4], 56)
	binary.LittleEndian.PutUint64(f[4:12], tGDMRoutingID)
	binary.LittleEndian.PutUint32(f[12:16], 6000)
	binary.LittleEndian.PutUint32(f[16:20], reqSq)
	binary.LittleEndian.PutUint32(f[20:24], 2<<16|1<<18|gdmFlagResp)
	binary.LittleEndian.PutUint64(f[32:40], tGDMDevID)
	binary.LittleEndian.PutUint64(f[40:48], tGDMDevID)
	binary.LittleEndian.PutUint32(f[48:52], msgID)
	binary.LittleEndian.PutUint16(f[52:54], errCode)
	binary.LittleEndian.PutUint16(f[54:56], 7)
	return f
}

// gdmCheckNoLeak fails if s contains any synthetic ID in hex, HEX or
// decimal form.
func gdmCheckNoLeak(t *testing.T, s string) {
	t.Helper()
	for _, id := range []uint64{tGDMRoutingID, tGDMDevID, tGDMTermID} {
		for _, form := range []string{fmt.Sprintf("%x", id), fmt.Sprintf("%X", id), fmt.Sprint(id)} {
			if strings.Contains(s, form) {
				t.Fatalf("output leaks an id: %q", form)
			}
		}
	}
}

func TestGDMReadReqLayout(t *testing.T) {
	for _, tc := range []struct {
		leaf string
		size int
	}{{"", 39}, {"ProWritable", 50}} {
		f, err := gdmBuildReadPlain(tGDMRoutingID, 3, tGDMDevID, tc.leaf)
		if err != nil {
			t.Fatal(err)
		}
		if len(f) != tc.size || int(gdmU16(f[2:4])) != tc.size {
			t.Fatalf("leaf %q: len=%d hdr=%d want %d", tc.leaf, len(f), gdmU16(f[2:4]), tc.size)
		}
		if f[0] != 0x7E || f[1] != 0xB7 {
			t.Fatalf("proto/sub = %02x/%02x", f[0], f[1])
		}
		flags := gdmU32(f[20:24])
		if gdmEncMode(flags) != 2 || gdmSendType(flags) != 3 || flags&gdmFlagAck != 0 || flags&gdmFlagResp != 0 || flags&gdmFlagZip != 0 {
			t.Fatalf("flags = %08x", flags)
		}
		if gdmU64(f[24:32]) != tGDMDevID || gdmU16(f[36:38]) != uint16(len(tc.leaf)) {
			t.Fatal("dst id / leaf length")
		}
		if string(f[38:38+len(tc.leaf)]) != tc.leaf || f[38+len(tc.leaf)] != 0 {
			t.Fatal("leaf bytes / NUL")
		}
	}
	if _, err := gdmBuildReadPlain(tGDMRoutingID, 3, tGDMDevID, strings.Repeat("x", 65)); err == nil {
		t.Fatal("long leaf accepted")
	}
}

func TestGDMReadReqEncryptRoundTrip(t *testing.T) {
	sk, pk := gdmTestKeys()
	for _, leaf := range []string{"", "ProWritable"} {
		plain, _ := gdmBuildReadPlain(tGDMRoutingID, 77, tGDMDevID, leaf)
		enc, err := gdmBuildReadReq(tGDMRoutingID, 77, tGDMDevID, leaf, sk, pk)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(enc[4:20], plain[4:20]) {
			t.Fatal("ids/sqnum not encrypted")
		}
		if !bytes.Equal(enc[20:24], plain[20:24]) {
			t.Fatal("flags must stay cleartext")
		}
		dec := append([]byte(nil), enc...)
		if !DecryptFrameMode2(dec, sk, pk) {
			t.Fatal("chkval did not verify after round trip")
		}
		InitChkval(plain)
		if !bytes.Equal(dec, plain) {
			t.Fatalf("round trip mismatch leaf %q", leaf)
		}
	}
}

func TestGDMBitAckRoundTrip(t *testing.T) {
	sk, pk := gdmTestKeys()
	enc := gdmBuildBitAck(0xB8, tGDMRoutingID, 0xDEAD, 0, sk, pk)
	if len(enc) != 32 || enc[0] != 0x7E || enc[1] != 0xB8 {
		t.Fatal("ack header")
	}
	dec := append([]byte(nil), enc...)
	if !DecryptFrameMode2(dec, sk, pk) {
		t.Fatal("ack chkval")
	}
	if gdmU64(dec[4:12]) != tGDMRoutingID || gdmU32(dec[12:16]) != 0xDEAD {
		t.Fatal("ack ids")
	}
	flags := gdmU32(dec[20:24])
	if flags != 2<<16|1<<20 || gdmU16(dec[24:26]) != 4 || gdmU16(dec[26:28]) != 0 {
		t.Fatalf("ack body flags=%08x", flags)
	}
}

func TestGDMAckRequired(t *testing.T) {
	cases := []struct {
		flags uint32
		want  bool
	}{
		{2<<16 | 3<<18 | gdmFlagResp, true},
		{2<<16 | 2<<18 | gdmFlagResp, true},
		{2<<16 | gdmFlagResp, false},
		{2<<16 | gdmFlagAck, false},
		{2<<16 | 1<<18, true},
		{2<<16 | 3<<18, true},
		{2<<16 | 2<<18, false},
	}
	for _, c := range cases {
		if got := gdmAckRequired(c.flags); got != c.want {
			t.Errorf("gdmAckRequired(%08x)=%v", c.flags, got)
		}
	}
}

func TestGDMFragmentDecodeAndAck(t *testing.T) {
	payload := bytes.Repeat([]byte{0x55}, 100)
	d := gdmBuildFragment(tGDMPeerID, 0x01020304, 2052, 3, 1, true, payload, 0xBEEF)
	h, p, err := gdmDecodeFragment(d)
	if err != nil {
		t.Fatal(err)
	}
	if h.PeerID != tGDMPeerID || h.Sqnum != 0x01020304 || h.OrigLen != 2052 || h.Count != 3 || h.Index != 1 || !h.OptLAN {
		t.Fatalf("decoded %+v", h)
	}
	if !bytes.Equal(p, payload) {
		t.Fatal("payload")
	}
	bad := append([]byte(nil), d...)
	bad[22] ^= 0x01
	if _, _, err := gdmDecodeFragment(bad); err == nil {
		t.Fatal("bad check accepted")
	}
	a := gdmBuildFragAck(h, 0x1234)
	if len(a) != 24 || a[0] != 0x70 || a[1] != 0x02 || gdmU16(a[2:4]) != 24 {
		t.Fatal("ack header")
	}
	key := gdmU16(a[20:22])
	var plain [16]byte
	for i := 0; i < 16; i += 2 {
		binary.LittleEndian.PutUint16(plain[i:], gdmU16(a[4+i:])^key)
	}
	if plain != h.Decoded || key|gdmFragPlainOR(plain[:]) != gdmU16(a[22:24]) {
		t.Fatal("ack does not echo decoded header")
	}
	if gdmU32(plain[8:12]) != 0x01020304 || plain[15] != 1 {
		t.Fatal("ack sqnum/index")
	}
}

func TestGDMReassemblyOutOfOrderWithDuplicates(t *testing.T) {
	frame := make([]byte, 2052)
	for i := range frame {
		frame[i] = byte(i * 31)
	}
	parts := gdmSplit(frame, 1008) // 1008+1008+36, as observed
	var dgrams [][]byte
	for i, p := range parts {
		dgrams = append(dgrams, gdmBuildFragment(tGDMPeerID, 9, 2052, uint8(len(parts)), uint8(i), false, p, uint16(0x100+i)))
	}
	order := []int{2, 0, 2, 0, 1, 1}
	r := gdmNewReassembler()
	now := time.Unix(1000, 0)
	var got []byte
	var states []string
	for _, i := range order {
		h, p, err := gdmDecodeFragment(dgrams[i])
		if err != nil {
			t.Fatal(err)
		}
		f, st := r.add(h, p, now)
		states = append(states, st)
		if f != nil {
			if got != nil {
				t.Fatal("delivered twice")
			}
			got = f
		}
	}
	want := []string{gdmFragStored, gdmFragStored, gdmFragDup, gdmFragDup, gdmFragComplete, gdmFragLate}
	if strings.Join(states, ",") != strings.Join(want, ",") {
		t.Fatalf("states %v want %v", states, want)
	}
	if !bytes.Equal(got, frame) {
		t.Fatal("reassembled bytes differ")
	}
	if r.buffered != 0 || len(r.partial) != 0 {
		t.Fatalf("buffered=%d partial=%d after completion", r.buffered, len(r.partial))
	}
}

func TestGDMReassemblySingleFragmentAndBadLength(t *testing.T) {
	r := gdmNewReassembler()
	now := time.Unix(0, 0)
	frame := bytes.Repeat([]byte{7}, 40)
	h, p, _ := gdmDecodeFragment(gdmBuildFragment(tGDMPeerID, 1, 40, 1, 0, false, frame, 1))
	if f, st := r.add(h, p, now); st != gdmFragComplete || !bytes.Equal(f, frame) {
		t.Fatalf("1-of-1: %s", st)
	}
	h, p, _ = gdmDecodeFragment(gdmBuildFragment(tGDMPeerID, 2, 50, 2, 0, false, frame[:20], 1))
	r.add(h, p, now)
	h, p, _ = gdmDecodeFragment(gdmBuildFragment(tGDMPeerID, 2, 50, 2, 1, false, frame[20:], 1))
	if f, st := r.add(h, p, now); f != nil || st != gdmFragBadSize {
		t.Fatalf("bad total accepted: %s", st)
	}
}

// The session reassembler lives for hours, so it is capped: at most
// gdmMaxPartials partials, 64 fragments per set, gdmMaxBufferedFrag bytes
// buffered, oldest partial evicted first, and TTL expiry frees bytes.
// Every active job may have a read in flight, so the caps hold a full
// reply for each of MaxControlJobs reads, and the done-set holds every
// reply such reads can complete within its TTL (one per job every 3 s).
func TestGDMReassemblerCaps(t *testing.T) {
	if gdmMaxPartials < 2*MaxControlJobs || gdmMaxBufferedFrag < MaxControlJobs*gdmMaxOrigLen {
		t.Fatalf("reassembler caps (%d partials, %d bytes) cannot hold one full reply per read in flight (%d)",
			gdmMaxPartials, gdmMaxBufferedFrag, MaxControlJobs)
	}
	if perJob := int(gdmFragDoneTTL / gdmConfirmSpacing); gdmMaxDoneEntries < MaxControlJobs*perJob {
		t.Fatalf("done-set cap %d < %d jobs x %d replies per %v", gdmMaxDoneEntries, MaxControlJobs, perJob, gdmFragDoneTTL)
	}
	r := gdmNewReassembler()
	now := time.Unix(100, 0)
	chunk := bytes.Repeat([]byte{1}, 1000)
	for i := 0; i < gdmMaxPartials+2; i++ {
		h, p, err := gdmDecodeFragment(gdmBuildFragment(tGDMPeerID, uint32(i), 2000, 2, 0, false, chunk, 1))
		if err != nil {
			t.Fatal(err)
		}
		if _, st := r.add(h, p, now.Add(time.Duration(i)*time.Millisecond)); st != gdmFragStored {
			t.Fatalf("i=%d: %s", i, st)
		}
	}
	if len(r.partial) != gdmMaxPartials || r.buffered != gdmMaxPartials*1000 {
		t.Fatalf("partials=%d buffered=%d", len(r.partial), r.buffered)
	}
	if _, ok := r.partial[gdmFragKey{tGDMPeerID, 0}]; ok {
		t.Fatal("oldest partial not evicted")
	}
	// A set that claims more than 64 fragments is refused outright.
	h, p, _ := gdmDecodeFragment(gdmBuildFragment(tGDMPeerID, 99, 30000, 100, 0, false, chunk, 1))
	if _, st := r.add(h, p, now); st != gdmFragOverCap {
		t.Fatalf("100-fragment set: %s", st)
	}
	// Byte cap: fill more big sets than the cap holds and watch the oldest
	// get evicted.
	r = gdmNewReassembler()
	big := bytes.Repeat([]byte{2}, 1400)
	evicted := false
	for set := uint32(0); set < 2*MaxControlJobs+4; set++ {
		for i := 0; i < 23; i++ { // 23 of 24 fragments: never complete
			h, p, _ := gdmDecodeFragment(gdmBuildFragment(tGDMPeerID, 7+set, 0x7fff, 24, uint8(i), false, big, 1))
			r.add(h, p, now.Add(time.Duration(set)*time.Millisecond))
			if r.buffered > gdmMaxBufferedFrag {
				t.Fatalf("buffered %d over cap", r.buffered)
			}
		}
		if _, ok := r.partial[gdmFragKey{tGDMPeerID, 7}]; !ok {
			evicted = true
		}
	}
	if !evicted || len(r.partial) > gdmMaxPartials {
		t.Fatalf("evicted=%v partials=%d", evicted, len(r.partial))
	}
	// TTL expiry releases everything.
	r.expire(now.Add(gdmFragPartialTTL + time.Second))
	if r.buffered != 0 || len(r.partial) != 0 {
		t.Fatalf("after expiry buffered=%d partial=%d", r.buffered, len(r.partial))
	}
}

// gdmAddFrag decodes and adds one fragment built from the arguments.
func gdmAddFrag(t *testing.T, r *gdmReassembler, sq uint32, origLen uint16, count, index uint8, payload []byte, now time.Time) ([]byte, string) {
	t.Helper()
	h, p, err := gdmDecodeFragment(gdmBuildFragment(tGDMPeerID, sq, origLen, count, index, false, payload, 1))
	if err != nil {
		t.Fatal(err)
	}
	return r.add(h, p, now)
}

// Two replies under one key: a fragment whose orig_len, count or (for an
// index already stored) bytes differ from the stored set discards the
// whole set and keeps the key as discarded, so no later fragment of
// either reply starts a new set under it. A repeat with the same bytes is
// a plain duplicate.
func TestGDMReassemblyCollisionDiscardsSet(t *testing.T) {
	now := time.Unix(500, 0)
	a := bytes.Repeat([]byte{0xA}, 24)
	b := bytes.Repeat([]byte{0xB}, 24)
	cases := []struct {
		name    string
		origLen uint16
		count   uint8
		index   uint8
		payload []byte
	}{
		{"orig-len", 70, 3, 1, b},
		{"count", 96, 4, 1, b},
		{"index-bytes", 72, 3, 0, b},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := gdmNewReassembler()
			if _, st := gdmAddFrag(t, r, 42, 72, 3, 0, a, now); st != gdmFragStored {
				t.Fatalf("first: %s", st)
			}
			if _, st := gdmAddFrag(t, r, 42, 72, 3, 0, a, now); st != gdmFragDup {
				t.Fatalf("same bytes again: %s", st)
			}
			if _, st := gdmAddFrag(t, r, 42, c.origLen, c.count, c.index, c.payload, now); st != gdmFragConflict {
				t.Fatalf("disagreeing fragment: %s", st)
			}
			if len(r.partial) != 0 || r.buffered != 0 {
				t.Fatalf("set kept: %d partials, %d bytes", len(r.partial), r.buffered)
			}
			// The rest of either reply never completes a set under the key.
			for i := uint8(0); i < 3; i++ {
				for _, p := range [][]byte{a, b} {
					if f, st := gdmAddFrag(t, r, 42, 72, 3, i, p, now.Add(time.Second)); f != nil || st != gdmFragDiscarded {
						t.Fatalf("fragment %d after the discard: %s", i, st)
					}
				}
			}
			// Other keys are untouched, and the discarded key frees up once
			// its done entry expires.
			if f, st := gdmAddFrag(t, r, 43, 24, 1, 0, a, now); st != gdmFragComplete || !bytes.Equal(f, a) {
				t.Fatalf("other key: %s", st)
			}
			later := now.Add(gdmFragDoneTTL + 2*time.Second)
			if _, st := gdmAddFrag(t, r, 42, 72, 3, 0, a, later); st != gdmFragStored {
				t.Fatalf("after the TTL: %s", st)
			}
		})
	}
}

// Completed keys stay in the done-set (a resent fragment of a delivered
// reply is ignored); when it is full the oldest entry goes, never all.
func TestGDMReassemblyDoneSetEvictsOldest(t *testing.T) {
	r := gdmNewReassembler()
	now := time.Unix(900, 0)
	one := bytes.Repeat([]byte{1}, 24)
	for i := 0; i < gdmMaxDoneEntries; i++ {
		if _, st := gdmAddFrag(t, r, uint32(1000+i), 24, 1, 0, one, now.Add(time.Duration(i)*time.Millisecond)); st != gdmFragComplete {
			t.Fatalf("set %d: %s", i, st)
		}
	}
	if _, st := gdmAddFrag(t, r, 1000, 24, 1, 0, one, now.Add(time.Second)); st != gdmFragLate {
		t.Fatalf("resent fragment of a delivered reply: %s", st)
	}
	gdmAddFrag(t, r, 5000, 24, 1, 0, one, now.Add(time.Second))
	if len(r.done) != gdmMaxDoneEntries {
		t.Fatalf("done-set holds %d, want %d", len(r.done), gdmMaxDoneEntries)
	}
	if _, ok := r.done[gdmFragKey{tGDMPeerID, 1000}]; ok {
		t.Fatal("oldest done entry kept")
	}
	if _, ok := r.done[gdmFragKey{tGDMPeerID, 1001}]; !ok {
		t.Fatal("a newer done entry was dropped")
	}
}

func TestGDMB8EndToEnd(t *testing.T) {
	sk, pk := gdmTestKeys()
	model := map[string]interface{}{
		"ProWritable": map[string]interface{}{
			"videoSetting": map[string]interface{}{"setVal": map[string]interface{}{
				"nightViewMode": 0x0102, "nightVisionCon": 1, "pad": strings.Repeat("x", 1900)}},
			"light": map[string]interface{}{"setVal": map[string]interface{}{"iRLight": 0}},
		},
		"Other": map[string]interface{}{"b": 1, "a": 2},
	}
	js, _ := json.Marshal(model)
	for _, zip := range []bool{false, true} {
		plain := gdmBuildB8Plain(3, js)
		if zip {
			plain = gdmZipStored(plain)
		}
		enc := append([]byte(nil), plain...)
		gdmEncryptRespMode2(enc, sk, pk)

		parts := gdmSplit(enc, 1008)
		r := gdmNewReassembler()
		var got []byte
		for _, i := range []int{1, 0, 1, len(parts) - 1, 0} {
			if i >= len(parts) {
				continue
			}
			d := gdmBuildFragment(tGDMPeerID, 5000, uint16(len(enc)), uint8(len(parts)), uint8(i), false, parts[i], 0x4242)
			h, p, err := gdmDecodeFragment(d)
			if err != nil {
				t.Fatal(err)
			}
			if f, _ := r.add(h, p, time.Unix(0, 0)); f != nil {
				got = f
			}
		}
		if !bytes.Equal(got, enc) {
			t.Fatalf("zip=%v: reassembly", zip)
		}
		dec := append([]byte(nil), got...)
		DecryptFrameMode2(dec, sk, pk)
		if gdmU64(dec[4:12]) != tGDMRoutingID || gdmU32(dec[16:20]) != 3 {
			t.Fatalf("zip=%v: routing/sqnum after decrypt", zip)
		}
		uf, err := gdmUnzipFrame(dec)
		if err != nil {
			t.Fatalf("zip=%v: %v", zip, err)
		}
		resp, err := gdmParseResp(uf)
		if err != nil || resp.Err != 0 || resp.ReqSqnum != 3 || !bytes.Equal(resp.JSON, js) {
			t.Fatalf("zip=%v: parse err=%v", zip, err)
		}
		root, err := gdmDecodeJSON(resp.JSON)
		if err != nil {
			t.Fatal(err)
		}
		nv := gdmExtractNV(root)
		if nv.NightViewMode != "258" || nv.Pan != "on" || nv.Fixed != "off" || nv.NightVisionCon != "1" || nv.IRLight != "0" ||
			!nv.NVMIsInt || nv.NVM != 0x0102 || !nv.NVMPresent {
			t.Fatalf("nv = %+v", nv)
		}
	}
}

func TestGDMB8ErrorAndLengthChecks(t *testing.T) {
	f := gdmBuildB8Plain(3, []byte(`{}`))
	f[38] = 9
	if _, err := gdmParseResp(f); err == nil {
		t.Fatal("bad json_len accepted")
	}
	f = gdmBuildB8Plain(3, []byte(`{}`))
	binary.LittleEndian.PutUint16(f[36:38], 0x1f6f)
	r, err := gdmParseResp(f)
	if err != nil || r.Err != 0x1f6f || r.JSON != nil {
		t.Fatal("error reply")
	}
}

func TestGDMExtractBareLeaf(t *testing.T) {
	root, _ := gdmDecodeJSON([]byte(`{"videoSetting":{"setVal":{"nightViewMode":[0,2]}}}`))
	nv := gdmExtractNV(root)
	if nv.Pan != "auto" || nv.Fixed != "on" || nv.NightViewMode != "array(len=2)" || nv.IRLight != "absent" || nv.NVMIsInt {
		t.Fatalf("%+v", nv)
	}
	root, _ = gdmDecodeJSON([]byte(`{"light":{}}`))
	if nv := gdmExtractNV(root); nv.NVMPresent {
		t.Fatalf("absent nightViewMode reported present: %+v", nv)
	}
}

func TestGDMNightViewWriteLayout(t *testing.T) {
	const msgID = 0x1234567
	f, err := gdmBuildNightViewWritePlain(tGDMRoutingID, 9, tGDMTermID, msgID, tGDMDevID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(f) != 98 || gdmU16(f[2:4]) != 98 {
		t.Fatalf("len=%d hdr=%d", len(f), gdmU16(f[2:4]))
	}
	if f[0] != 0x7E || f[1] != 0xAE {
		t.Fatalf("proto/sub %02x/%02x", f[0], f[1])
	}
	flags := gdmU32(f[20:24])
	if gdmEncMode(flags) != 2 || gdmSendType(flags) != 3 || flags&(gdmFlagAck|gdmFlagResp|gdmFlagZip) != 0 || flags&0xffff != 0 {
		t.Fatalf("flags %08x", flags)
	}
	if gdmU64(f[4:12]) != tGDMRoutingID || gdmU32(f[12:16]) != 9 || gdmU64(f[24:32]) != tGDMTermID || gdmU32(f[32:36]) != msgID {
		t.Fatal("routing/sqnum/term/msg_id")
	}
	if gdmU16(f[36:38]) != 1 || f[38] != 4 || f[39] != 45 || gdmU16(f[40:42]) != 1 || gdmU64(f[42:50]) != tGDMDevID {
		t.Fatal("dst flag/trg_type/lengths/dst")
	}
	if string(f[50:95]) != "ProWritable.videoSetting.setVal.nightViewMode" || f[95] != 0 {
		t.Fatal("path + NUL")
	}
	if f[96] != '1' || f[97] != 0 {
		t.Fatal("value + NUL")
	}
	g, _ := gdmBuildNightViewWritePlain(tGDMRoutingID, 9, tGDMTermID, msgID, tGDMDevID, 0x0102)
	if len(g) != 100 || gdmU16(g[40:42]) != 3 || string(g[96:99]) != "258" || g[99] != 0 {
		t.Fatal("3-digit value layout")
	}
	for _, bad := range []int64{3, 0x0300, 0x010000, -1, 0x0203} {
		if _, err := gdmBuildNightViewWritePlain(tGDMRoutingID, 9, tGDMTermID, msgID, tGDMDevID, bad); err == nil {
			t.Fatalf("value %#x accepted", bad)
		}
	}
	if _, err := gdmBuildNightViewWritePlain(tGDMRoutingID, 9, tGDMTermID, 1, 0, 1); err == nil {
		t.Fatal("builder accepted dst 0")
	}
	sk, pk := gdmTestKeys()
	enc, err := gdmBuildNightViewWriteReq(tGDMRoutingID, 9, tGDMTermID, msgID, tGDMDevID, 1, sk, pk)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(enc[4:20], f[4:20]) || !bytes.Equal(enc[0:4], f[0:4]) || !bytes.Equal(enc[20:24], f[20:24]) {
		t.Fatal("header encryption shape")
	}
	dec := append([]byte(nil), enc...)
	if !DecryptFrameMode2(dec, sk, pk) {
		t.Fatal("chkval did not verify")
	}
	InitChkval(f)
	if !bytes.Equal(dec, f) {
		t.Fatal("round trip mismatch")
	}
}

func TestGDMValidNightView(t *testing.T) {
	for v, want := range map[int64]bool{0: true, 1: true, 2: true, 0x0100: true, 0x0202: true, 0x0201: true,
		3: false, 0x0300: false, 0x0203: false, 0x010000: false, -1: false} {
		if gdmValidNightView(v) != want {
			t.Errorf("gdmValidNightView(%#x) != %v", v, want)
		}
	}
	for i := 0; i < 50; i++ {
		if id := gdmNewMsgID(); id == 0 || id > 0x7fffffff {
			t.Fatalf("msg id %d", id)
		}
	}
}

func TestGDMParseWriteResp(t *testing.T) {
	r, err := gdmParseWriteResp(gdmAFPlain(4, 99, 20000))
	if err != nil || r.ReqSqnum != 4 || r.MsgID != 99 || r.Err != 20000 || !r.HasB54 || r.B54 != 7 || !gdmWriteErrOK(r.Err) {
		t.Fatalf("%+v %v", r, err)
	}
	if gdmWriteErrOK(5) {
		t.Fatal("5 is not success")
	}
	if _, err := gdmParseWriteResp(gdmAFPlain(4, 99, 0)[:50]); err == nil {
		t.Fatal("short accepted")
	}
}
