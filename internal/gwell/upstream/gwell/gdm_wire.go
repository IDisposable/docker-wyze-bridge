// gdm_wire.go: pure wire-format helpers for the GDM data-object read
// (0xB7 -> 0xB8) and the single night-vision write (0xAE -> 0xAF).
//
// The byte layouts and checks here were proven against a live GW_DUO.
// Every package-level name carries a gdm prefix so this package gains no
// short generic names. Nothing in this file does I/O or logs.
//
// The only frames that can be built here are the 0xB7 read request, the
// two kinds of acknowledgement (24-byte 0x70/0x02 fragment ACK, 32-byte
// bit-20 GUTES ACK) and the one 0xAE write whose path is a constant.
package gwell

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

// Protocol and frame constants.
const (
	gdmProtoRouted  = 0x7E
	gdmProtoPlain   = 0x7F
	gdmProtoFrag    = 0x70
	gdmProtoMTP     = 0xC0
	gdmFragTypeData = 0x01
	gdmFragTypeAck  = 0x02

	gdmSubRead = 0xB7
	gdmSubResp = 0xB8

	gdmHdrLen      = 24
	gdmMaxDatagram = 0x601  // datagrams with [2:4] >= this are dropped (FUN_0015974c:75)
	gdmMaxOrigLen  = 0x8000 // fragment orig_len limit (FUN_0015974c:83)
	gdmBaseLen     = 0x26   // 0xB7 base length before leaf + NUL
	gdmMaxLeafLen  = 64
	gdmAckLen      = 32
	gdmFragAckLen  = 24
	gdmB8MinLen    = 41 // header 40 + trailing NUL

	gdmFlagZip     = 1 << 0
	gdmFlagAck     = 1 << 20
	gdmFlagResp    = 1 << 21
	gdmEncModeMode = 2

	// gdmLeafProWritable is the only leaf the control path reads.
	gdmLeafProWritable = "ProWritable"
)

// Write-path constants (the minimum write budget is gdmMinWriteBudget in
// gdm_control.go).
const (
	gdmSubWrite     = 0xAE // trg_type 4 (send_data_object_mesg:63-64)
	gdmSubWriteResp = 0xAF // reply sub = request sub + 1 (on_rcvfrm_resp:16)

	// gdmNightViewPath is the ONLY path this package can write
	// (com/gwell/common/constants/IotVideoCons.java:33).
	gdmNightViewPath = "ProWritable.videoSetting.setVal.nightViewMode"

	gdmWriteBaseLen = 0x2a // send_data_object_mesg:72
	gdmWriteDstLen  = 8    // send_data_object_mesg:95
	gdmTrgTypeSet   = 4    // nativeSetData: 4 unless the path contains "Action"
	gdmAFMinLen     = 54   // through err_code [52:54]

	gdmMaxNightView = 0x0202

	gdmErrCodeOK      = 0
	gdmErrCodeOKJava  = 20000 // 0x4e20; 0x4e21 is the native timeout code
	gdmWriteFlagsMode = gdmEncModeMode<<16 | 3<<18

	// gdmAEReplyWait bounds the wait for the 0xAE ACK and the 0xAF.
	gdmAEReplyWait = 6 * time.Second
)

func gdmU16(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }
func gdmU32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }
func gdmU64(b []byte) uint64 { return binary.LittleEndian.Uint64(b) }

func gdmEncMode(flags uint32) uint32  { return (flags >> 16) & 3 }
func gdmSendType(flags uint32) uint32 { return (flags >> 18) & 3 }

// ---------------------------------------------------------------------
// 0xB7 read request
// ---------------------------------------------------------------------

// gdmBuildReadPlain lays out the cleartext 0xB7 frame. Length is
// 0x26 + len(leaf) + 1: 39 for the empty leaf, 50 for "ProWritable".
func gdmBuildReadPlain(routingID uint64, sqnum uint32, dstID uint64, leaf string) ([]byte, error) {
	if len(leaf) > gdmMaxLeafLen {
		return nil, errors.New("leaf too long")
	}
	total := gdmBaseLen + len(leaf) + 1
	f := make([]byte, total)
	f[0] = gdmProtoRouted
	f[1] = gdmSubRead
	binary.LittleEndian.PutUint16(f[2:4], uint16(total))
	binary.LittleEndian.PutUint64(f[4:12], routingID)
	binary.LittleEndian.PutUint32(f[12:16], sqnum)
	// [16:20] chkval, filled by EncryptFrameMode2 (InitChkval).
	binary.LittleEndian.PutUint32(f[20:24], gdmEncModeMode<<16|3<<18) // mode 2, send-type 3, bits 20/21 clear
	binary.LittleEndian.PutUint64(f[24:32], dstID)
	// [32:36] zero.
	binary.LittleEndian.PutUint16(f[36:38], uint16(len(leaf)))
	copy(f[38:], leaf)
	// [38+n] NUL already zero.
	return f, nil
}

// gdmBuildReadReq returns the encrypted 0xB7 request ready to send.
func gdmBuildReadReq(routingID uint64, sqnum uint32, dstID uint64, leaf string, sessionKey, pwdKey *RC5Key) ([]byte, error) {
	f, err := gdmBuildReadPlain(routingID, sqnum, dstID, leaf)
	if err != nil {
		return nil, err
	}
	EncryptFrameMode2(f, sessionKey, pwdKey)
	return f, nil
}

// ---------------------------------------------------------------------
// 32-byte bit-20 ACK
// ---------------------------------------------------------------------

// gdmBuildBitAckPlain lays out the cleartext 32-byte ACK for a received
// frame of sub-type sub (NOT sub+1) whose own sqnum is replySqnum.
func gdmBuildBitAckPlain(sub byte, routingID uint64, replySqnum uint32, code uint16) []byte {
	f := make([]byte, gdmAckLen)
	f[0] = gdmProtoRouted
	f[1] = sub
	binary.LittleEndian.PutUint16(f[2:4], gdmAckLen)
	binary.LittleEndian.PutUint64(f[4:12], routingID)
	binary.LittleEndian.PutUint32(f[12:16], replySqnum)
	binary.LittleEndian.PutUint32(f[20:24], gdmEncModeMode<<16|gdmFlagAck)
	binary.LittleEndian.PutUint16(f[24:26], 4)
	binary.LittleEndian.PutUint16(f[26:28], code)
	return f
}

func gdmBuildBitAck(sub byte, routingID uint64, replySqnum uint32, code uint16, sessionKey, pwdKey *RC5Key) []byte {
	f := gdmBuildBitAckPlain(sub, routingID, replySqnum, code)
	EncryptFrameMode2(f, sessionKey, pwdKey) // InitChkval first, then encrypt (native order)
	return f
}

// gdmAckRequired mirrors iv_gutes_on_rcvpkt for a frame that
// decrypted and passed the routing filter.
func gdmAckRequired(flags uint32) bool {
	st := gdmSendType(flags)
	switch {
	case flags&gdmFlagAck != 0:
		return false
	case flags&gdmFlagResp != 0:
		return st != 0
	default:
		return st == 1 || st == 3
	}
}

// ---------------------------------------------------------------------
// 0x70 fragments
// ---------------------------------------------------------------------

type gdmFragHeader struct {
	PeerID  uint64
	Sqnum   uint32
	OrigLen uint16
	Count   uint8
	OptLAN  bool
	Index   uint8
	Decoded [16]byte // decoded [4:20], echoed verbatim in the ACK
}

// gdmFragPlainOR returns the OR of the 8 plain u16 words of [4:20].
func gdmFragPlainOR(plain []byte) uint16 {
	var or uint16
	for i := 0; i < 16; i += 2 {
		or |= gdmU16(plain[i:])
	}
	return or
}

// gdmEncodeFragHeader writes plain (decoded [4:20]) into d[4:24] using
// key (iv_gute_fragment_encode: check = key | OR(plain), then XOR).
func gdmEncodeFragHeader(d []byte, plain [16]byte, key uint16) {
	check := key | gdmFragPlainOR(plain[:])
	for i := 0; i < 16; i += 2 {
		binary.LittleEndian.PutUint16(d[4+i:], gdmU16(plain[i:])^key)
	}
	binary.LittleEndian.PutUint16(d[20:22], key)
	binary.LittleEndian.PutUint16(d[22:24], check)
}

// gdmDecodeFragment validates and decodes a 0x70/0x01 datagram.
func gdmDecodeFragment(d []byte) (gdmFragHeader, []byte, error) {
	var h gdmFragHeader
	if len(d) < gdmHdrLen+1 || d[0] != gdmProtoFrag || d[1] != gdmFragTypeData {
		return h, nil, errors.New("not-a-fragment")
	}
	if int(gdmU16(d[2:4])) != len(d) || len(d) >= gdmMaxDatagram {
		return h, nil, errors.New("bad-length")
	}
	key := gdmU16(d[20:22])
	for i := 0; i < 16; i += 2 {
		binary.LittleEndian.PutUint16(h.Decoded[i:], gdmU16(d[4+i:])^key)
	}
	if key|gdmFragPlainOR(h.Decoded[:]) != gdmU16(d[22:24]) {
		return h, nil, errors.New("bad-check")
	}
	h.PeerID = gdmU64(h.Decoded[0:8])
	h.Sqnum = gdmU32(h.Decoded[8:12])
	h.OrigLen = gdmU16(h.Decoded[12:14])
	h.Count = h.Decoded[14] & 0x7f
	h.OptLAN = h.Decoded[14]&0x80 != 0
	h.Index = h.Decoded[15]
	if h.OrigLen > gdmMaxOrigLen || h.OrigLen < gdmHdrLen {
		return h, nil, errors.New("bad-orig-len")
	}
	if h.Count == 0 || h.Index >= h.Count {
		return h, nil, errors.New("bad-index")
	}
	return h, d[gdmHdrLen:], nil
}

// gdmBuildFragAck builds the 24-byte 0x70/0x02 ACK for a decoded
// fragment (iv_gute_fragment_init_ack: echo decoded [4:20], fresh key).
func gdmBuildFragAck(h gdmFragHeader, key uint16) []byte {
	a := make([]byte, gdmFragAckLen)
	a[0] = gdmProtoFrag
	a[1] = gdmFragTypeAck
	binary.LittleEndian.PutUint16(a[2:4], gdmFragAckLen)
	gdmEncodeFragHeader(a, h.Decoded, key)
	return a
}

// gdmRandKey16 is a fresh fragment-ACK key.
func gdmRandKey16() uint16 {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return uint16(time.Now().UnixNano())
	}
	return binary.LittleEndian.Uint16(b[:])
}

// ---------------------------------------------------------------------
// Reassembly
// ---------------------------------------------------------------------

const (
	gdmFragPartialTTL = 10 * time.Second
	gdmFragDoneTTL    = 30 * time.Second

	// Caps, needed because the reassembler lives as long as the session.
	// They scale with the reads in flight at once, which is at most
	// MaxControlJobs (gdm_control.go):
	// 8 partials and room for two full-size replies per read. A job reads
	// at most every 3 s, so one gets at most 10 replies per gdmFragDoneTTL;
	// the done-set holds 16 keys per job, which leaves room for discarded
	// keys too.
	gdmMaxPartials     = 8 * MaxControlJobs
	gdmMaxFragsPerSet  = 64
	gdmMaxBufferedFrag = 2 * MaxControlJobs * gdmMaxOrigLen
	gdmMaxDoneEntries  = 16 * MaxControlJobs
)

type gdmFragKey struct {
	peer  uint64
	sqnum uint32
}

type gdmFragPartial struct {
	origLen uint16
	count   uint8
	parts   map[uint8][]byte
	bytes   int
	created time.Time
}

// gdmFragDone is a key whose set is finished: reassembled, or discarded
// because two replies collided under it.
type gdmFragDone struct {
	at        time.Time
	discarded bool
}

// gdmReassembler joins 0x70 fragments by (peer ID, fragment sqnum), as
// the native receiver keys them (iv_gutes_find_rcvfrag_pkt). Several
// replies are reassembled at once, one per read in flight. It never
// emits a frame built from fragments that disagree: a fragment whose key
// matches a stored set but whose orig_len, count or (for an index
// already stored) bytes differ means two replies share the key, and the
// whole set is discarded and its key kept in the done-set, so no later
// fragment of either reply can start a new set under it. Both replies
// are lost; their reads end without a reply and follow the caller's
// retry rule.
//
// One collision cannot be seen here: two replies of the same orig_len
// and count under one key whose fragments arrive so that every index is
// first filled by one of them and the set completes before any index
// repeats. That needs the server to stamp two replies with the same
// fragment sqnum; the sqnum it uses is one large counter for the whole
// session, different for every reply.
type gdmReassembler struct {
	partial  map[gdmFragKey]*gdmFragPartial
	done     map[gdmFragKey]gdmFragDone
	buffered int // bytes held across all partials
}

func gdmNewReassembler() *gdmReassembler {
	return &gdmReassembler{partial: map[gdmFragKey]*gdmFragPartial{}, done: map[gdmFragKey]gdmFragDone{}}
}

// Fragment outcomes.
const (
	gdmFragStored    = "stored"
	gdmFragDup       = "duplicate"
	gdmFragLate      = "already-complete"
	gdmFragComplete  = "complete"
	gdmFragConflict  = "conflict"
	gdmFragDiscarded = "discarded"
	gdmFragBadSize   = "bad-size"
	gdmFragOverCap   = "over-cap"
)

// empty reports whether nothing is held (cheap idle check for tick).
func (r *gdmReassembler) empty() bool { return len(r.partial) == 0 && len(r.done) == 0 }

func (r *gdmReassembler) drop(k gdmFragKey) {
	if p := r.partial[k]; p != nil {
		r.buffered -= p.bytes
		delete(r.partial, k)
	}
}

// dropOldest evicts the oldest partial other than keep. It reports
// whether anything was evicted.
func (r *gdmReassembler) dropOldest(keep gdmFragKey) bool {
	var oldest gdmFragKey
	var t time.Time
	found := false
	for k, p := range r.partial {
		if k == keep {
			continue
		}
		if !found || p.created.Before(t) {
			oldest, t, found = k, p.created, true
		}
	}
	if found {
		r.drop(oldest)
	}
	return found
}

// finish moves k to the done-set, evicting the oldest entry when full.
func (r *gdmReassembler) finish(k gdmFragKey, now time.Time, discarded bool) {
	r.drop(k)
	if _, ok := r.done[k]; !ok && len(r.done) >= gdmMaxDoneEntries {
		var oldest gdmFragKey
		var t time.Time
		first := true
		for dk, d := range r.done {
			if first || d.at.Before(t) {
				oldest, t, first = dk, d.at, false
			}
		}
		delete(r.done, oldest)
	}
	r.done[k] = gdmFragDone{at: now, discarded: discarded}
}

// add stores one decoded fragment. It returns the reassembled (still
// encrypted, maybe zipped) inner frame when the set is complete.
func (r *gdmReassembler) add(h gdmFragHeader, payload []byte, now time.Time) ([]byte, string) {
	r.expire(now)
	k := gdmFragKey{h.PeerID, h.Sqnum}
	if d, ok := r.done[k]; ok {
		if d.discarded {
			return nil, gdmFragDiscarded
		}
		return nil, gdmFragLate
	}
	if h.Count > gdmMaxFragsPerSet || len(payload) > gdmMaxBufferedFrag {
		return nil, gdmFragOverCap
	}
	p := r.partial[k]
	if p == nil {
		for len(r.partial) >= gdmMaxPartials && r.dropOldest(k) {
		}
		p = &gdmFragPartial{origLen: h.OrigLen, count: h.Count, parts: map[uint8][]byte{}, created: now}
		r.partial[k] = p
	} else if p.origLen != h.OrigLen || p.count != h.Count {
		r.finish(k, now, true)
		return nil, gdmFragConflict
	}
	if old, ok := p.parts[h.Index]; ok {
		if !bytes.Equal(old, payload) {
			r.finish(k, now, true)
			return nil, gdmFragConflict
		}
		return nil, gdmFragDup
	}
	for r.buffered+len(payload) > gdmMaxBufferedFrag && r.dropOldest(k) {
	}
	if r.buffered+len(payload) > gdmMaxBufferedFrag {
		r.drop(k)
		return nil, gdmFragOverCap
	}
	p.parts[h.Index] = append([]byte(nil), payload...)
	p.bytes += len(payload)
	r.buffered += len(payload)
	if len(p.parts) < int(p.count) {
		return nil, gdmFragStored
	}
	frame, ok := gdmAssemble(p)
	r.finish(k, now, false)
	if !ok {
		return nil, gdmFragBadSize
	}
	return frame, gdmFragComplete
}

// gdmAssemble concatenates the parts. All non-last parts must share one
// size (taken from the fragments themselves, not from our MTU), and the
// total must equal orig_len.
func gdmAssemble(p *gdmFragPartial) ([]byte, bool) {
	n := int(p.count)
	fragSize := len(p.parts[0])
	total := 0
	for i := 0; i < n; i++ {
		part, ok := p.parts[uint8(i)]
		if !ok || len(part) == 0 {
			return nil, false
		}
		if i < n-1 && len(part) != fragSize {
			return nil, false
		}
		total += len(part)
	}
	if total != int(p.origLen) {
		return nil, false
	}
	out := make([]byte, 0, total)
	for i := 0; i < n; i++ {
		out = append(out, p.parts[uint8(i)]...)
	}
	return out, true
}

func (r *gdmReassembler) expire(now time.Time) {
	for k, p := range r.partial {
		if now.Sub(p.created) > gdmFragPartialTTL {
			r.drop(k)
		}
	}
	for k, d := range r.done {
		if now.Sub(d.at) > gdmFragDoneTTL {
			delete(r.done, k)
		}
	}
}

// ---------------------------------------------------------------------
// Unzip and 0xB8 parsing
// ---------------------------------------------------------------------

// gdmUnzipFrame expands a DECRYPTED frame whose flags bit0 is set. The
// returned frame has [2:4] = orig+24 and the low 16 flag bits cleared.
// Frames with bit0 clear are returned unchanged.
func gdmUnzipFrame(frame []byte) ([]byte, error) {
	if len(frame) < gdmHdrLen {
		return nil, errors.New("short-frame")
	}
	flags := gdmU32(frame[20:24])
	if flags&gdmFlagZip == 0 {
		return frame, nil
	}
	want := int((flags >> 1) & 0x7fff)
	payload := frame[gdmHdrLen:]
	csize, dsize, err := gdmQLZSizes(payload)
	if err != nil || csize != len(payload) || dsize != want {
		return nil, errors.New("zip-size-mismatch")
	}
	plain, err := gdmQLZDecompress(payload)
	if err != nil || len(plain) != want {
		return nil, errors.New("unzip-failed")
	}
	out := make([]byte, gdmHdrLen+len(plain))
	copy(out, frame[:gdmHdrLen])
	copy(out[gdmHdrLen:], plain)
	binary.LittleEndian.PutUint16(out[2:4], uint16(len(out)))
	binary.LittleEndian.PutUint32(out[20:24], flags&0xffff0000)
	return out, nil
}

type gdmResp struct {
	ReqSqnum uint32
	HasJSON  bool
	Err      uint16
	JSON     []byte
}

// gdmParseResp parses a decrypted, unzipped 0xB8 frame.
func gdmParseResp(frame []byte) (gdmResp, error) {
	var r gdmResp
	if len(frame) < 40 || frame[1] != gdmSubResp {
		return r, errors.New("not-0xb8")
	}
	r.ReqSqnum = gdmU32(frame[16:20])
	if int(gdmU16(frame[2:4])) != len(frame) {
		return r, errors.New("frame-length-mismatch")
	}
	if gdmU32(frame[20:24])&gdmFlagResp == 0 {
		return r, errors.New("resp-bit-clear")
	}
	r.Err = gdmU16(frame[36:38])
	r.HasJSON = frame[32]&1 != 0
	if r.Err != 0 {
		return r, nil
	}
	if !r.HasJSON {
		return r, errors.New("no-json-flag")
	}
	jl := int(gdmU16(frame[38:40]))
	if len(frame) != jl+gdmB8MinLen {
		return r, errors.New("json-length-mismatch")
	}
	r.JSON = frame[40 : 40+jl]
	return r, nil
}

// ---------------------------------------------------------------------
// JSON extraction: only nightViewMode, nightVisionCon, iRLight.
// ---------------------------------------------------------------------

type gdmNVReport struct {
	NightViewMode  string // integer form, or kind if not a number
	Pan, Fixed     string // per-lens auto/off/on
	NightVisionCon string
	IRLight        string
	NVM            int64 // nightViewMode when NVMIsInt
	NVMIsInt       bool  // nightViewMode is a plain JSON integer
	NVMPresent     bool  // nightViewMode key exists
}

// gdmDecodeJSON parses the 0xB8 body. Native hands it to cJSON_Parse as
// a NUL-terminated C string (giot_get_gdm_data_object_resp:93-95, 122),
// so json_len may or may not count a trailing NUL, and anything after
// the first NUL is ignored there; do the same here.
func gdmDecodeJSON(js []byte) (map[string]interface{}, error) {
	if i := bytes.IndexByte(js, 0); i >= 0 {
		js = js[:i]
	}
	js = bytes.TrimRight(js, " \t\r\n")
	var root map[string]interface{}
	if err := json.Unmarshal(js, &root); err != nil {
		return nil, errors.New("json-parse")
	}
	return root, nil
}

func gdmLookup(m map[string]interface{}, path ...string) (interface{}, bool) {
	var cur interface{} = m
	for _, p := range path {
		obj, ok := cur.(map[string]interface{})
		if !ok {
			return nil, false
		}
		if cur, ok = obj[p]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// gdmProWritable returns the ProWritable object: root.ProWritable when
// present, else root itself when it looks like the bare leaf (has
// videoSetting or light), since the reply shape for a leaf read is not
// confirmed.
func gdmProWritable(root map[string]interface{}) map[string]interface{} {
	if v, ok := root["ProWritable"].(map[string]interface{}); ok {
		return v
	}
	if _, ok := root["videoSetting"]; ok {
		return root
	}
	if _, ok := root["light"]; ok {
		return root
	}
	return nil
}

// gdmLensMode names one Gwell lens byte (0 auto, 1 off, 2 on).
func gdmLensMode(b int64) string {
	switch b {
	case 0:
		return "auto"
	case 1:
		return "off"
	case 2:
		return "on"
	}
	return "unknown(" + strconv.FormatInt(b, 10) + ")"
}

func gdmAsInt(v interface{}) (int64, bool) {
	f, ok := v.(float64)
	if !ok || f != float64(int64(f)) {
		return 0, false
	}
	return int64(f), true
}

// gdmScalar renders a value as a number or bool; anything else as its
// kind.
func gdmScalar(v interface{}, present bool) string {
	if !present {
		return "absent"
	}
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(t)
	case float64:
		if i, ok := gdmAsInt(t); ok {
			return strconv.FormatInt(i, 10)
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	case string:
		return "string(len=" + strconv.Itoa(len(t)) + ")"
	case []interface{}:
		return "array(len=" + strconv.Itoa(len(t)) + ")"
	case map[string]interface{}:
		return "object"
	}
	return "unknown"
}

func gdmExtractNV(root map[string]interface{}) gdmNVReport {
	r := gdmNVReport{Pan: "n/a", Fixed: "n/a"}
	pw := gdmProWritable(root)
	nvm, ok := gdmLookup(pw, "videoSetting", "setVal", "nightViewMode")
	r.NightViewMode = gdmScalar(nvm, ok)
	r.NVMPresent = ok
	if ok {
		if i, isInt := gdmAsInt(nvm); isInt {
			r.NVM, r.NVMIsInt = i, true
			// One byte per lens, byte 0 = Pan Cam, byte 1 = Fixed Cam.
			r.Pan = gdmLensMode(i & 0xff)
			r.Fixed = gdmLensMode((i >> 8) & 0xff)
		} else if arr, isArr := nvm.([]interface{}); isArr && len(arr) >= 2 {
			if a, ok := gdmAsInt(arr[0]); ok {
				r.Pan = gdmLensMode(a)
			}
			if b, ok := gdmAsInt(arr[1]); ok {
				r.Fixed = gdmLensMode(b)
			}
		}
	}
	v, ok := gdmLookup(pw, "videoSetting", "setVal", "nightVisionCon")
	r.NightVisionCon = gdmScalar(v, ok)
	v, ok = gdmLookup(pw, "light", "setVal", "iRLight")
	r.IRLight = gdmScalar(v, ok)
	return r
}

// ---------------------------------------------------------------------
// The one write
// ---------------------------------------------------------------------

// gdmValidNightView: two lens bytes, each 0 auto / 1 off / 2 on;
// nothing above byte 1.
func gdmValidNightView(v int64) bool {
	if v < 0 || v > gdmMaxNightView {
		return false
	}
	return v&0xff <= 2 && (v>>8)&0xff <= 2
}

// gdmNewMsgID mirrors the native msg_id: 31 random bits
// (send_data_object_mesg:73-77), and nonzero because the Java caller
// treats a non-positive id as an error (MessageMgr.java:963).
func gdmNewMsgID() uint32 {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 1
	}
	v := binary.LittleEndian.Uint32(b[:]) & 0x7fffffff
	if v == 0 {
		v = 1
	}
	return v
}

// gdmBuildNightViewWritePlain lays out the cleartext 0xAE frame for
// gdmNightViewPath = value (decimal text). 98 bytes for a 1-digit value.
//
//	[0]      0x7E (add_send_pkt:106-108, once certified)
//	[1]      0xAE
//	[2:4]    0x2a + 8 + len(path)+1 + len(value)+1
//	[4:12]   routing id (add_send_pkt:108, = certify session id)
//	[12:16]  sqnum (session counter, add_send_pkt:58-63)
//	[16:20]  chkval (EncryptFrameMode2 -> InitChkval)
//	[20:24]  mode 2, send-type 3, bits 0-15/20/21 clear
//	[24:32]  term_id (send_data_object_mesg:79, = token access id)
//	[32:36]  msg_id
//	[36:38]  u16 flags, bit 0 = dst present (:94)
//	[38]     trg_type 4 (:91)
//	[39]     path length (:101)
//	[40:42]  value length (:108)
//	[42:50]  dst id = device TID (:93)
//	[50:]    path, NUL, value, NUL (:98-110)
func gdmBuildNightViewWritePlain(routingID uint64, sqnum uint32, termID uint64, msgID uint32, dstID uint64, value int64) ([]byte, error) {
	if !gdmValidNightView(value) {
		return nil, errors.New("bad value")
	}
	// The dst-present bit is always set below; native omits the dst
	// block for dst 0 (send_data_object_mesg:92-96), so refuse it.
	if dstID == 0 {
		return nil, errors.New("zero dst")
	}
	val := strconv.FormatInt(value, 10)
	total := gdmWriteBaseLen + gdmWriteDstLen + len(gdmNightViewPath) + 1 + len(val) + 1
	f := make([]byte, total)
	f[0] = gdmProtoRouted
	f[1] = gdmSubWrite
	binary.LittleEndian.PutUint16(f[2:4], uint16(total))
	binary.LittleEndian.PutUint64(f[4:12], routingID)
	binary.LittleEndian.PutUint32(f[12:16], sqnum)
	binary.LittleEndian.PutUint32(f[20:24], gdmWriteFlagsMode)
	binary.LittleEndian.PutUint64(f[24:32], termID)
	binary.LittleEndian.PutUint32(f[32:36], msgID)
	binary.LittleEndian.PutUint16(f[36:38], 1)
	f[38] = gdmTrgTypeSet
	f[39] = byte(len(gdmNightViewPath))
	binary.LittleEndian.PutUint16(f[40:42], uint16(len(val)))
	binary.LittleEndian.PutUint64(f[42:50], dstID)
	off := gdmWriteBaseLen + gdmWriteDstLen
	copy(f[off:], gdmNightViewPath)
	off += len(gdmNightViewPath) + 1
	copy(f[off:], val)
	return f, nil
}

// gdmBuildNightViewWriteReq returns the encrypted 0xAE: chkval first,
// then encryption, exactly as gdmBuildReadReq (add_send_pkt:110-113,
// 157).
func gdmBuildNightViewWriteReq(routingID uint64, sqnum uint32, termID uint64, msgID uint32, dstID uint64, value int64, sessionKey, pwdKey *RC5Key) ([]byte, error) {
	f, err := gdmBuildNightViewWritePlain(routingID, sqnum, termID, msgID, dstID, value)
	if err != nil {
		return nil, err
	}
	EncryptFrameMode2(f, sessionKey, pwdKey)
	return f, nil
}

// gdmWriteResp is a parsed 0xAF (send_data_object_mesg_resp:77-80).
type gdmWriteResp struct {
	ReqSqnum uint32 // [16:20], the gutes-level match (on_rcvfrm_resp:15)
	MsgID    uint32 // [48:52]
	Err      uint16 // [52:54]
	B54      uint16 // [54:56]
	HasB54   bool
}

// gdmParseWriteResp parses a decrypted, unzipped 0xAF frame.
func gdmParseWriteResp(frame []byte) (gdmWriteResp, error) {
	var r gdmWriteResp
	if len(frame) < gdmAFMinLen || frame[1] != gdmSubWriteResp {
		return r, errors.New("not-0xaf")
	}
	if int(gdmU16(frame[2:4])) != len(frame) {
		return r, errors.New("frame-length-mismatch")
	}
	if gdmU32(frame[20:24])&gdmFlagResp == 0 {
		return r, errors.New("resp-bit-clear")
	}
	r.ReqSqnum = gdmU32(frame[16:20])
	r.MsgID = gdmU32(frame[48:52])
	r.Err = gdmU16(frame[52:54])
	if len(frame) >= 56 {
		r.B54 = gdmU16(frame[54:56])
		r.HasB54 = true
	}
	return r, nil
}

func gdmWriteErrOK(code uint16) bool { return code == gdmErrCodeOK || code == gdmErrCodeOKJava }
