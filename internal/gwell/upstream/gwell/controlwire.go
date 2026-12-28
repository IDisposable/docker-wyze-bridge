package gwell

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Wire format of the GDM settings frames: a 0xB7 read of a data object
// and its 0xB8 reply, a 0xAE write and its 0xAF reply, the ACKs, and
// the 0x70 fragments a long reply arrives in. Layouts are from
// IDisposable/docker-wyze-bridge PR #195, which proved them on a
// GW_DUO.
//
// A routed frame (0x7E) has a 24-byte header:
//
//	[0] 0x7E  [1] sub  [2:4] length  [4:12] routing ID  [12:16] sqnum
//	[16:20] chkval; in a reply, the sqnum of the request
//	[20:24] flags: bit 0 zipped (bits 1-15 unzipped length), bits 16-17
//	        encryption mode, bits 18-19 send type, bit 20 ACK, bit 21 reply
const (
	ctlProtoRouted = 0x7E
	ctlProtoFrag   = 0x70
	ctlFragData    = 0x01
	ctlFragAck     = 0x02

	ctlSubRead      = 0xB7
	ctlSubReadResp  = 0xB8
	ctlSubWrite     = 0xAE
	ctlSubWriteResp = 0xAF

	ctlHdrLen       = 24
	ctlMaxDatagram  = 0x601
	ctlMaxFrame     = 0x8000
	ctlFlagZip      = 1 << 0
	ctlFlagAck      = 1 << 20
	ctlFlagResp     = 1 << 21
	ctlModeSendType = 2<<16 | 3<<18

	// ctlLeafProWritable is the data object that holds the writable
	// settings.
	ctlLeafProWritable = "ProWritable"

	// The write's target type.
	ctlTrgTypeAction = 3
	ctlTrgTypeSet    = 4

	// ctlResetPosition is the action that resets the position of a GW_DUO.
	ctlResetPosition = "Action.resetPos.stVal"
	// ctlErrOKApp is the success code some firmware puts in a 0xAF.
	ctlErrOKApp = 20000
)

func le16(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }
func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }
func le64(b []byte) uint64 { return binary.LittleEndian.Uint64(b) }

// ctlHeader fills the common header of a frame we send.
func ctlHeader(f []byte, sub byte, routingID uint64, sqnum, flags uint32) {
	f[0] = ctlProtoRouted
	f[1] = sub
	binary.LittleEndian.PutUint16(f[2:], uint16(len(f)))
	binary.LittleEndian.PutUint64(f[4:], routingID)
	binary.LittleEndian.PutUint32(f[12:], sqnum)
	binary.LittleEndian.PutUint32(f[20:], flags)
}

// buildReadReq is the clear 0xB7 read of leaf on device dst.
//
//	[24:32] device TID  [32:36] 0  [36:38] leaf length  [38:] leaf, NUL
func buildReadReq(routingID uint64, sqnum uint32, dst uint64, leaf string) []byte {
	f := make([]byte, 0x26+len(leaf)+1)
	ctlHeader(f, ctlSubRead, routingID, sqnum, ctlModeSendType)
	binary.LittleEndian.PutUint64(f[24:], dst)
	binary.LittleEndian.PutUint16(f[36:], uint16(len(leaf)))
	copy(f[38:], leaf)
	return f
}

// buildWrite is the clear 0xAE that sets path, a setting or an action, to
// value on device dst.
// termID is the access ID of the session's token.
//
//	[24:32] term ID  [32:36] message ID  [36:38] 1 (dst present)
//	[38] target type  [39] path length  [40:42] value length
//	[42:50] device TID  [50:] path, NUL, decimal value, NUL
func buildWrite(routingID uint64, sqnum uint32, termID uint64, msgID uint32, dst uint64, path string, value int) []byte {
	val := strconv.Itoa(value)
	f := make([]byte, 0x2a+8+len(path)+1+len(val)+1)
	ctlHeader(f, ctlSubWrite, routingID, sqnum, ctlModeSendType)
	binary.LittleEndian.PutUint64(f[24:], termID)
	binary.LittleEndian.PutUint32(f[32:], msgID)
	binary.LittleEndian.PutUint16(f[36:], 1)
	f[38] = ctlTrgTypeSet
	if strings.HasPrefix(path, "Action.") {
		f[38] = ctlTrgTypeAction
	}
	f[39] = byte(len(path))
	binary.LittleEndian.PutUint16(f[40:], uint16(len(val)))
	binary.LittleEndian.PutUint64(f[42:], dst)
	off := 50 + copy(f[50:], path) + 1
	copy(f[off:], val)
	return f
}

// buildAck is the clear 32-byte ACK of a received frame: the frame's sub
// type and its own sqnum.
func buildAck(sub byte, routingID uint64, sqnum uint32) []byte {
	f := make([]byte, 32)
	ctlHeader(f, sub, routingID, sqnum, 2<<16|ctlFlagAck)
	binary.LittleEndian.PutUint16(f[24:], 4)
	return f
}

// ackRequired says whether a received frame with flags wants an ACK.
func ackRequired(flags uint32) bool {
	st := (flags >> 18) & 3
	switch {
	case flags&ctlFlagAck != 0:
		return false
	case flags&ctlFlagResp != 0:
		return st != 0
	default:
		return st == 1 || st == 3
	}
}

// fragment is a decoded 0x70 data fragment. The header words [4:20] are
// XORed with the key at [20:22]; [22:24] is the key ORed with every
// clear word.
//
//	[0:8] peer ID  [8:12] sqnum  [12:14] frame length
//	[14] count (bit 7: LAN)  [15] index
type fragment struct {
	clear   [16]byte
	peer    uint64
	sqnum   uint32
	total   int
	count   int
	index   int
	payload []byte
}

func fragCheck(clear []byte, key uint16) uint16 {
	c := key
	for i := 0; i < 16; i += 2 {
		c |= le16(clear[i:])
	}
	return c
}

func parseFragment(d []byte) (fragment, error) {
	var f fragment
	if len(d) <= ctlHdrLen || d[0] != ctlProtoFrag || d[1] != ctlFragData ||
		int(le16(d[2:])) != len(d) || len(d) >= ctlMaxDatagram {
		return f, errors.New("not a fragment")
	}
	key := le16(d[20:])
	for i := 0; i < 16; i += 2 {
		binary.LittleEndian.PutUint16(f.clear[i:], le16(d[4+i:])^key)
	}
	if fragCheck(f.clear[:], key) != le16(d[22:]) {
		return f, errors.New("fragment check")
	}
	f.peer = le64(f.clear[0:])
	f.sqnum = le32(f.clear[8:])
	f.total = int(le16(f.clear[12:]))
	f.count = int(f.clear[14] & 0x7f)
	f.index = int(f.clear[15])
	if f.total < ctlHdrLen || f.total > ctlMaxFrame || f.count == 0 || f.index >= f.count {
		return f, errors.New("fragment header")
	}
	f.payload = d[ctlHdrLen:]
	return f, nil
}

// buildFragAck is the 24-byte ACK of a fragment: its clear header,
// encoded again with a new key.
func buildFragAck(f fragment, key uint16) []byte {
	a := make([]byte, ctlHdrLen)
	a[0] = ctlProtoFrag
	a[1] = ctlFragAck
	binary.LittleEndian.PutUint16(a[2:], ctlHdrLen)
	for i := 0; i < 16; i += 2 {
		binary.LittleEndian.PutUint16(a[4+i:], le16(f.clear[i:])^key)
	}
	binary.LittleEndian.PutUint16(a[20:], key)
	binary.LittleEndian.PutUint16(a[22:], fragCheck(f.clear[:], key))
	return a
}

// Reassembly limits. A control session lives for a minute at most and
// has few reads in flight, so small caps do.
const (
	fragTTL      = 10 * time.Second
	fragDoneTTL  = 30 * time.Second
	fragMaxSets  = 16
	fragMaxCount = 64
)

type fragKey struct {
	peer  uint64
	sqnum uint32
}

type fragSet struct {
	total, count int
	parts        map[int][]byte
	at           time.Time
}

// reassembler joins fragments by (peer ID, sqnum). A set whose
// fragments disagree is dropped. A finished key is kept for fragDoneTTL
// so a resent fragment does not start a new set.
type reassembler struct {
	sets map[fragKey]*fragSet
	done map[fragKey]time.Time
}

func newReassembler() *reassembler {
	return &reassembler{sets: map[fragKey]*fragSet{}, done: map[fragKey]time.Time{}}
}

// add stores f and returns the whole frame when the set is complete.
func (r *reassembler) add(f fragment, now time.Time) []byte {
	for k, s := range r.sets {
		if now.Sub(s.at) > fragTTL {
			delete(r.sets, k)
		}
	}
	for k, t := range r.done {
		if now.Sub(t) > fragDoneTTL {
			delete(r.done, k)
		}
	}
	k := fragKey{f.peer, f.sqnum}
	if _, ok := r.done[k]; ok || f.count > fragMaxCount {
		return nil
	}
	s := r.sets[k]
	if s == nil {
		if len(r.sets) >= fragMaxSets {
			return nil
		}
		s = &fragSet{total: f.total, count: f.count, parts: map[int][]byte{}, at: now}
		r.sets[k] = s
	}
	old, seen := s.parts[f.index]
	if s.total != f.total || s.count != f.count || (seen && !bytes.Equal(old, f.payload)) {
		delete(r.sets, k)
		r.done[k] = now
		return nil
	}
	if seen {
		return nil
	}
	s.parts[f.index] = append([]byte(nil), f.payload...)
	if len(s.parts) < s.count {
		return nil
	}
	delete(r.sets, k)
	r.done[k] = now
	out := make([]byte, 0, s.total)
	for i := range s.count {
		p := s.parts[i]
		if i < s.count-1 && len(p) != len(s.parts[0]) {
			return nil
		}
		out = append(out, p...)
	}
	if len(out) != s.total {
		return nil
	}
	return out
}

// unzipFrame expands a decrypted frame whose zip flag is set. The
// result has the unzipped length and the low 16 flag bits clear.
func unzipFrame(f []byte) ([]byte, error) {
	flags := le32(f[20:])
	if flags&ctlFlagZip == 0 {
		return f, nil
	}
	plain, err := qlzDecompress(f[ctlHdrLen:])
	if err != nil {
		return nil, err
	}
	if len(plain) != int((flags>>1)&0x7fff) {
		return nil, errors.New("unzipped length")
	}
	out := append(append(make([]byte, 0, ctlHdrLen+len(plain)), f[:ctlHdrLen]...), plain...)
	binary.LittleEndian.PutUint16(out[2:], uint16(len(out)))
	binary.LittleEndian.PutUint32(out[20:], flags&0xffff0000)
	return out, nil
}

// parseReadResp returns the JSON of a decrypted, unzipped 0xB8.
//
//	[32] bit 0: JSON present  [36:38] error  [38:40] JSON length
//	[40:] JSON, NUL
func parseReadResp(f []byte) ([]byte, error) {
	if len(f) < 40 || f[1] != ctlSubReadResp || int(le16(f[2:])) != len(f) {
		return nil, errors.New("bad 0xB8")
	}
	if code := le16(f[36:]); code != 0 {
		return nil, &ControlError{Op: "read", Code: int(code)}
	}
	n := int(le16(f[38:]))
	if f[32]&1 == 0 || len(f) != 40+n+1 {
		return nil, errors.New("bad 0xB8 body")
	}
	js := f[40 : 40+n]
	if i := bytes.IndexByte(js, 0); i >= 0 {
		js = js[:i]
	}
	return js, nil
}

// parseWriteResp checks a decrypted, unzipped 0xAF for msgID.
//
//	[48:52] message ID  [52:54] error
func parseWriteResp(f []byte, msgID uint32) error {
	if len(f) < 54 || f[1] != ctlSubWriteResp || int(le16(f[2:])) != len(f) {
		return errors.New("bad 0xAF")
	}
	if code := le16(f[52:]); code != 0 && code != ctlErrOKApp {
		return &ControlError{Op: "write", Code: int(code)}
	}
	if le32(f[48:]) != msgID {
		return errors.New("0xAF message ID mismatch")
	}
	return nil
}

// Setting is a ProWritable number with one field of bits per lens. A write
// can name only the settings in this package.
type Setting struct {
	group, prop string // with no prop, setVal is the number itself
	bits        int    // width of the field of one lens
	min, max    int    // lowest and highest value of a write
	oneField    bool   // one field for the camera, not one per lens
}

// NightViewMode has 0 auto, 1 off, 2 on.
var NightViewMode = Setting{group: "videoSetting", prop: "nightViewMode", bits: 8, max: 2}

// Settings are the settings by the name that the bridge uses. 1 is on, or
// dusk for night_trigger; motion_sensitivity is 1 to 100, pan_speed 1 to 10.
// motion_level is the same property as motion_sensitivity on a GW_BE1: 0 is
// the highest of five levels.
var Settings = map[string]Setting{
	"night_trigger":  {group: "videoSetting", prop: "nightVisionCon", bits: 8, max: 1},
	"irled":          {group: "light", prop: "iRLight", bits: 8, max: 1},
	"status_light":   {group: "light", prop: "statusLight", bits: 8, max: 1, oneField: true},
	"motion_tagging": {group: "motionDetect", prop: "motionTagging", bits: 1, max: 1},

	"motion_sensitivity": {group: "motionDetect", prop: "sensitivity", bits: 8, min: 1, max: 100},
	"motion_level":       {group: "motionDetect", prop: "sensitivity", bits: 8, max: 4, oneField: true},
	"wdr":                {group: "videoSetting", prop: "enableWDR", bits: 1, max: 1, oneField: true},
	"rotate":             {group: "videoSetting", prop: "flip", bits: 1, max: 1, oneField: true},
	"time_watermark":     {group: "videoSetting", prop: "showTimestamp", bits: 1, max: 1, oneField: true},
	"logo_watermark":     {group: "videoSetting", prop: "showLogo", bits: 1, max: 1, oneField: true},
	"record_sound":       {group: "videoSetting", prop: "recordSound", bits: 1, max: 1, oneField: true},
	"motion_tracking":    {group: "motionDetect", prop: "motionTracking", bits: 1, max: 1, oneField: true},
	"pan_cruise":         {group: "autoCycle", prop: "enable", bits: 1, max: 1, oneField: true},
	"pan_speed":          {group: "rotateSpeed", bits: 8, min: 1, max: 10, oneField: true},
}

func (s Setting) path() string {
	path := ctlLeafProWritable + "." + s.group + ".setVal"
	if s.prop != "" {
		path += "." + s.prop
	}
	return path
}

// String is the name of the setting on the camera.
func (s Setting) String() string { return cmp.Or(s.prop, s.group) }

// Takes says whether n can be written to a lens.
func (s Setting) Takes(n int) bool { return n >= s.min && n <= s.max }

// Valid says whether v is two lens fields, each 0 to max.
func (s Setting) Valid(v int) bool {
	mask := 1<<s.bits - 1
	return v >= 0 && v>>(2*s.bits) == 0 && v&mask <= s.max && v>>s.bits <= s.max
}

// With puts n in the fields of the first lenses lenses of v.
func (s Setting) With(v, lenses, n int) int {
	if s.oneField {
		lenses = 1
	}
	for i := range lenses {
		v = s.WithLens(v, i, n)
	}
	return v
}

// WithLens puts n in the field of one lens of v; lens 0 is the first.
func (s Setting) WithLens(v, lens, n int) int {
	shift := s.bits * lens
	return v&^((1<<s.bits-1)<<shift) | n<<shift
}

// First is the value of the first lens in v.
func (s Setting) First(v int) int { return v & (1<<s.bits - 1) }

// ErrNoSetting is a setting that the camera's document does not have.
var ErrNoSetting = errors.New("the camera does not have this setting")

// Read finds the setting in a ProWritable JSON document.
func (s Setting) Read(prowritable []byte) (int, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(prowritable), &root); err != nil {
		return 0, err
	}
	if pw, ok := root["ProWritable"]; ok {
		root = nil
		if err := json.Unmarshal(pw, &root); err != nil {
			return 0, err
		}
	}
	var g struct {
		SetVal json.RawMessage `json:"setVal"`
	}
	if len(root[s.group]) == 0 {
		return 0, fmt.Errorf("%w: %s", ErrNoSetting, s.path())
	}
	if err := json.Unmarshal(root[s.group], &g); err != nil {
		return 0, fmt.Errorf("%s: %w", s.path(), err)
	}
	raw := g.SetVal
	if s.prop != "" && len(raw) > 0 {
		var props map[string]json.RawMessage
		if err := json.Unmarshal(raw, &props); err != nil {
			return 0, fmt.Errorf("%s: %w", s.path(), err)
		}
		raw = props[s.prop]
	}
	if len(raw) == 0 {
		return 0, fmt.Errorf("%w: %s", ErrNoSetting, s.path())
	}
	// A number, or the same in quotes.
	n, err := strconv.Atoi(strings.Trim(string(raw), `"`))
	if err != nil || !s.Valid(n) {
		return 0, fmt.Errorf("bad %s %s", s, raw)
	}
	return n, nil
}
