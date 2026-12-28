package gwell

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBuildReadReqLayout(t *testing.T) {
	f := buildReadReq(0x1122334455667788, 7, 0xAABB, ctlLeafProWritable)
	if len(f) != 50 || int(le16(f[2:])) != 50 {
		t.Fatalf("length %d", len(f))
	}
	if f[0] != 0x7E || f[1] != 0xB7 || le64(f[4:]) != 0x1122334455667788 || le32(f[12:]) != 7 {
		t.Fatalf("header % x", f[:24])
	}
	if le32(f[20:]) != 2<<16|3<<18 || le64(f[24:]) != 0xAABB || le16(f[36:]) != 11 {
		t.Fatalf("body % x", f[20:40])
	}
	if string(f[38:49]) != "ProWritable" || f[49] != 0 {
		t.Fatalf("leaf %q", f[38:])
	}
}

const nightViewPath = "ProWritable.videoSetting.setVal.nightViewMode"

func TestSettings(t *testing.T) {
	js := []byte(`{"ProWritable":{"light":{"setVal":{"iRLight":257,"statusLight":"1"}},"motionDetect":{"setVal":{"motionTagging":2}}}}`)
	for _, tc := range []struct {
		name          string
		before        int
		one, both     int // one lens on, both lenses off
		path          string
		notInDocument bool
	}{
		{"irled", 0x0101, 0x0101, 0, "ProWritable.light.setVal.iRLight", false},
		{"status_light", 1, 1, 0, "ProWritable.light.setVal.statusLight", false},
		{"motion_tagging", 2, 3, 0, "ProWritable.motionDetect.setVal.motionTagging", false},
		{"night_trigger", 0, 0, 0, "ProWritable.videoSetting.setVal.nightVisionCon", true},
	} {
		s := Settings[tc.name]
		if s.path() != tc.path {
			t.Errorf("%s: path %s", tc.name, s.path())
		}
		v, err := s.Read(js)
		if tc.notInDocument {
			if !errors.Is(err, ErrNoSetting) {
				t.Errorf("%s: %d, %v", tc.name, v, err)
			}
			continue
		}
		if err != nil || v != tc.before || s.With(v, 1, 1) != tc.one || s.With(v, 2, 0) != tc.both {
			t.Errorf("%s: %#x, %v, one on %#x, both off %#x", tc.name, v, err, s.With(v, 1, 1), s.With(v, 2, 0))
		}
	}
	if s := Settings["status_light"]; s.With(0, 2, 1) != 1 {
		t.Error("status_light has a field per lens")
	}
	if s := Settings["motion_sensitivity"]; s.With(0x1420, 2, 50) != 0x3232 || s.Takes(0) || !s.Takes(100) || s.Takes(101) {
		t.Error("motion_sensitivity")
	}
	if s := Settings["rotate"]; s.path() != "ProWritable.videoSetting.setVal.flip" || s.With(0, 2, 1) != 1 || s.Takes(2) {
		t.Error("rotate")
	}
	if s := Settings["pan_cruise"]; s.path() != "ProWritable.autoCycle.setVal.enable" || s.With(0, 2, 1) != 1 {
		t.Errorf("pan_cruise: %s %d", s.path(), s.With(0, 2, 1))
	}
	speed := Settings["pan_speed"]
	if v, err := speed.Read([]byte(`{"rotateSpeed":{"setVal":6,"t":1}}`)); v != 6 || err != nil || speed.path() != "ProWritable.rotateSpeed.setVal" {
		t.Errorf("pan_speed: %s %d %v", speed.path(), v, err)
	}
	if _, err := speed.Read(js); !errors.Is(err, ErrNoSetting) {
		t.Errorf("no pan_speed: %v", err)
	}
	if Settings["motion_tagging"].Valid(4) || Settings["irled"].Valid(2) || !Settings["irled"].Valid(0x0100) {
		t.Error("Valid")
	}
}

func TestBuildWriteLayout(t *testing.T) {
	f := buildWrite(1, 9, 0x42, 0x1234, 0xCAFE, nightViewPath, 2)
	if len(f) != 98 || int(le16(f[2:])) != 98 || f[1] != 0xAE {
		t.Fatalf("length %d sub %#x", len(f), f[1])
	}
	if le64(f[24:]) != 0x42 || le32(f[32:]) != 0x1234 || le16(f[36:]) != 1 || f[38] != 4 {
		t.Fatalf("fields % x", f[24:42])
	}
	if int(f[39]) != len(nightViewPath) || le16(f[40:]) != 1 || le64(f[42:]) != 0xCAFE {
		t.Fatalf("lengths % x", f[38:50])
	}
	want := nightViewPath + "\x002\x00"
	if string(f[50:]) != want {
		t.Fatalf("tail %q", f[50:])
	}

	f = buildWrite(1, 9, 0x42, 0x1234, 0xCAFE, ctlResetPosition, 1)
	if f[38] != 3 || string(f[50:]) != "Action.resetPos.stVal\x001\x00" {
		t.Errorf("action: target type %d, tail %q", f[38], f[50:])
	}
}

func TestAckRequired(t *testing.T) {
	cases := []struct {
		flags uint32
		want  bool
	}{
		{3 << 18, true},
		{1 << 18, true},
		{2 << 18, false},
		{0, false},
		{ctlFlagResp | 3<<18, true},
		{ctlFlagResp, false},
		{ctlFlagAck | 3<<18, false},
	}
	for _, c := range cases {
		if got := ackRequired(c.flags); got != c.want {
			t.Errorf("ackRequired(%#x) = %v", c.flags, got)
		}
	}
}

// makeFragments splits frame into 0x70 fragments of size bytes.
func makeFragments(frame []byte, peer uint64, sqnum uint32, size int) [][]byte {
	count := (len(frame) + size - 1) / size
	var out [][]byte
	for i := range count {
		part := frame[i*size : min((i+1)*size, len(frame))]
		var clear [16]byte
		binary.LittleEndian.PutUint64(clear[0:], peer)
		binary.LittleEndian.PutUint32(clear[8:], sqnum)
		binary.LittleEndian.PutUint16(clear[12:], uint16(len(frame)))
		clear[14] = byte(count)
		clear[15] = byte(i)
		key := uint16(0x5a5a + i)
		d := make([]byte, ctlHdrLen+len(part))
		d[0], d[1] = ctlProtoFrag, ctlFragData
		binary.LittleEndian.PutUint16(d[2:], uint16(len(d)))
		for j := 0; j < 16; j += 2 {
			binary.LittleEndian.PutUint16(d[4+j:], le16(clear[j:])^key)
		}
		binary.LittleEndian.PutUint16(d[20:], key)
		binary.LittleEndian.PutUint16(d[22:], fragCheck(clear[:], key))
		copy(d[ctlHdrLen:], part)
		out = append(out, d)
	}
	return out
}

func TestFragmentParseAndAck(t *testing.T) {
	frame := bytes.Repeat([]byte{1, 2, 3}, 100)
	frags := makeFragments(frame, 77, 1000, 128)
	if len(frags) != 3 {
		t.Fatalf("%d fragments", len(frags))
	}
	f, err := parseFragment(frags[1])
	if err != nil {
		t.Fatal(err)
	}
	if f.peer != 77 || f.sqnum != 1000 || f.total != 300 || f.count != 3 || f.index != 1 {
		t.Fatalf("%+v", f)
	}
	ack := buildFragAck(f, 0x1357)
	if len(ack) != 24 || ack[0] != 0x70 || ack[1] != 0x02 {
		t.Fatalf("ack % x", ack)
	}
	for i := 0; i < 16; i += 2 {
		if le16(ack[4+i:])^0x1357 != le16(f.clear[i:]) {
			t.Fatalf("ack word %d", i)
		}
	}
	bad := append([]byte(nil), frags[0]...)
	bad[22] ^= 0xff
	if _, err := parseFragment(bad); err == nil {
		t.Error("bad check accepted")
	}
}

func TestReassembler(t *testing.T) {
	now := time.Now()
	frame := bytes.Repeat([]byte("0123456789"), 50)
	frags := makeFragments(frame, 1, 5, 100)
	r := newReassembler()
	var got []byte
	for _, i := range []int{4, 0, 0, 2, 1, 3} {
		f, _ := parseFragment(frags[i])
		if out := r.add(f, now); out != nil {
			got = out
		}
	}
	if !bytes.Equal(got, frame) {
		t.Fatalf("reassembled %d bytes", len(got))
	}
	// A resent fragment of a finished set starts nothing.
	f, _ := parseFragment(frags[0])
	if r.add(f, now) != nil || len(r.sets) != 0 {
		t.Fatal("resent fragment started a set")
	}

	// Two replies under one key: the set is dropped.
	a := makeFragments(frame, 1, 6, 100)
	b := makeFragments(bytes.Repeat([]byte("x"), 500), 1, 6, 100)
	fa, _ := parseFragment(a[0])
	fb, _ := parseFragment(b[0])
	r.add(fa, now)
	if r.add(fb, now) != nil || len(r.sets) != 0 {
		t.Fatal("conflicting set kept")
	}
	for _, d := range a[1:] {
		f, _ := parseFragment(d)
		if r.add(f, now) != nil {
			t.Fatal("dropped key reassembled")
		}
	}
}

func TestNightViewJSON(t *testing.T) {
	cases := map[string]int{
		`{"ProWritable":{"videoSetting":{"setVal":{"nightViewMode":514,"nightVisionCon":1}}}}`: 514,
		`{"videoSetting":{"setVal":{"nightViewMode":1}},"light":{}}`:                           1,
	}
	for js, want := range cases {
		got, err := NightViewMode.Read([]byte(js))
		if err != nil || got != want {
			t.Errorf("%s: %d, %v", js, got, err)
		}
	}
	for _, js := range []string{`{}`, `{"videoSetting":{"setVal":{"nightViewMode":3}}}`, `{"videoSetting":{"setVal":{"nightViewMode":"x"}}}`, `[`} {
		if _, err := NightViewMode.Read([]byte(js)); err == nil {
			t.Errorf("%s accepted", js)
		}
	}
}

func TestSetLensModes(t *testing.T) {
	if got := NightViewMode.With(0x0100, 2, 2); got != 0x0202 {
		t.Errorf("both: %#x", got)
	}
	if got := NightViewMode.With(0x0100, 1, 2); got != 0x0102 {
		t.Errorf("one: %#x", got)
	}
}

// fakeServer is the P2P server side of a control session.
type fakeServer struct {
	t       *testing.T
	conn    *net.UDPConn
	routing uint64
	sess    *RC5Key
	pwd     *RC5Key

	mu       sync.Mutex
	peer     *net.UDPAddr
	sqnum    uint32
	fragAcks int
	acks     []byte // sub types of the ACKs we got
	writes   []string
	held     [][][]byte // replies held back by holdReplies

	dropRequests bool
	fragSize     int
	zip          bool
	writeErr     uint16
	holdReplies  int
	json         func(tid uint64) string
}

func newFakeServer(t *testing.T, setup ...func(*fakeServer)) (*fakeServer, *ControlSession) {
	t.Helper()
	sc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 16)
	for i := range key {
		key[i] = byte(i * 7)
	}
	fs := &fakeServer{t: t, conn: sc, routing: 0xABCDEF0123, sess: NewRC5Key(key), pwd: NewPasswordKey(), sqnum: 5000}
	fs.json = func(tid uint64) string {
		return fmt.Sprintf(`{"ProWritable":{"tid":%d,"videoSetting":{"setVal":{"nightViewMode":514}}}}`, tid)
	}
	cc, err := net.DialUDP("udp", nil, sc.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	cs := newControlSession(cc, fs.routing, 0x99, fs.sess, fs.pwd,
		[]DeviceInfo{{Name: "CAM_A", TID: 0xA1}, {Name: "CAM_B", TID: 0xB2}, {Name: "DUP", TID: 1}, {Name: "DUP", TID: 2}}, 100)
	go cs.readLoop()
	for _, f := range setup {
		f(fs)
	}
	go fs.serve()
	t.Cleanup(func() {
		cs.Close()
		sc.Close()
	})
	return fs, cs
}

// encryptResp encrypts a reply frame. [16:20] holds the request's
// sqnum, so there is no chkval.
func (fs *fakeServer) encryptResp(f []byte) {
	fs.sess.EncryptBlock(f[12:20])
	end := 24 + GetEncryptDataLen(f)
	for off := 24; off+8 <= end; off += 8 {
		fs.sess.EncryptBlock(f[off : off+8])
	}
	EncryptID(f, fs.pwd)
}

func (fs *fakeServer) send(b []byte) {
	fs.mu.Lock()
	peer := fs.peer
	fs.mu.Unlock()
	_, _ = fs.conn.WriteToUDP(b, peer)
}

func (fs *fakeServer) nextSq() uint32 {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.sqnum++
	return fs.sqnum
}

func (fs *fakeServer) serve() {
	buf := make([]byte, 65536)
	for {
		n, addr, err := fs.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		fs.mu.Lock()
		fs.peer = addr
		fs.mu.Unlock()
		d := append([]byte(nil), buf[:n]...)
		if d[0] == ctlProtoFrag {
			fs.mu.Lock()
			fs.fragAcks++
			fs.mu.Unlock()
			continue
		}
		flags := le32(d[20:])
		if !DecryptFrameMode2(d, fs.sess, fs.pwd) {
			fs.t.Errorf("request chkval")
			continue
		}
		if flags&ctlFlagAck != 0 {
			fs.mu.Lock()
			fs.acks = append(fs.acks, d[1])
			fs.mu.Unlock()
			continue
		}
		if fs.dropRequests {
			continue
		}
		reqSq := le32(d[12:])
		ack := buildAck(d[1], fs.routing, reqSq)
		EncryptFrameMode2(ack, fs.sess, fs.pwd)
		fs.send(ack)
		switch d[1] {
		case ctlSubRead:
			fs.reply(fs.readResp(reqSq, le64(d[24:])))
		case ctlSubWrite:
			nul := bytes.IndexByte(d[50:], 0)
			val := strings.TrimRight(string(d[50+nul+1:]), "\x00")
			fs.mu.Lock()
			fs.writes = append(fs.writes, string(d[50:50+nul])+"="+val)
			fs.mu.Unlock()
			f := make([]byte, 56)
			ctlHeader(f, ctlSubWriteResp, fs.routing, fs.nextSq(), 2<<16|3<<18|ctlFlagResp)
			binary.LittleEndian.PutUint32(f[16:], reqSq)
			copy(f[48:52], d[32:36])
			fs.mu.Lock()
			binary.LittleEndian.PutUint16(f[52:], fs.writeErr)
			fs.mu.Unlock()
			fs.encryptResp(f)
			fs.reply([][]byte{f})
		}
	}
}

// reply sends datagrams, or holds them while holdReplies is above 0
// and then sends the held ones newest first.
func (fs *fakeServer) reply(ds [][]byte) {
	fs.mu.Lock()
	if fs.holdReplies > 0 {
		fs.holdReplies--
		fs.held = append(fs.held, ds)
		if fs.holdReplies > 0 {
			fs.mu.Unlock()
			return
		}
		ds = nil
		for i := len(fs.held) - 1; i >= 0; i-- {
			ds = append(ds, fs.held[i]...)
		}
		fs.held = nil
	}
	fs.mu.Unlock()
	for _, d := range ds {
		fs.send(d)
	}
}

func (fs *fakeServer) readResp(reqSq uint32, tid uint64) [][]byte {
	js := fs.json(tid)
	f := make([]byte, 40+len(js)+1)
	flags := uint32(2<<16 | 3<<18 | ctlFlagResp)
	ctlHeader(f, ctlSubReadResp, fs.routing, fs.nextSq(), flags)
	binary.LittleEndian.PutUint32(f[16:], reqSq)
	f[32] = 1
	binary.LittleEndian.PutUint16(f[38:], uint16(len(js)))
	copy(f[40:], js)
	if fs.zip {
		payload := f[24:]
		z := qlzCompress(payload)
		f = append(f[:24:24], z...)
		binary.LittleEndian.PutUint16(f[2:], uint16(len(f)))
		binary.LittleEndian.PutUint32(f[20:], flags|1|uint32(len(payload))<<1)
	}
	fs.encryptResp(f)
	if fs.fragSize == 0 {
		return [][]byte{f}
	}
	return makeFragments(f, 0x77, fs.nextSq()*1000, fs.fragSize)
}

func TestControlReadFragmentedZipped(t *testing.T) {
	big := strings.Repeat(`"pad":"abcdefgh",`, 30)
	fs, cs := newFakeServer(t, func(fs *fakeServer) {
		fs.zip = true
		fs.fragSize = 40
		fs.json = func(uint64) string {
			return `{"ProWritable":{` + big + `"videoSetting":{"setVal":{"nightViewMode":513}}}}`
		}
	})
	tid, err := cs.Device("CAM_A")
	if err != nil {
		t.Fatal(err)
	}
	js, err := cs.ReadProWritable(context.Background(), tid)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := NightViewMode.Read(js); err != nil || v != 0x0201 {
		t.Fatalf("night view %#x, %v", v, err)
	}
	time.Sleep(50 * time.Millisecond)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.fragAcks < 2 {
		t.Errorf("fragment ACKs %d", fs.fragAcks)
	}
	if !bytes.Equal(fs.acks, []byte{ctlSubReadResp}) {
		t.Errorf("ACKs % x", fs.acks)
	}
}

func TestControlConcurrentReads(t *testing.T) {
	_, cs := newFakeServer(t, func(fs *fakeServer) { fs.holdReplies = 2 })
	var wg sync.WaitGroup
	for _, tid := range []uint64{0xA1, 0xB2} {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			js, err := cs.ReadProWritable(ctx, tid)
			if err != nil {
				t.Errorf("tid %#x: %v", tid, err)
				return
			}
			if !strings.Contains(string(js), fmt.Sprintf(`"tid":%d`, tid)) {
				t.Errorf("tid %#x got %s", tid, js)
			}
		})
	}
	wg.Wait()
}

func TestControlWrite(t *testing.T) {
	fs, cs := newFakeServer(t)
	if err := cs.Write(context.Background(), 0xB2, NightViewMode, 0x0101); err != nil {
		t.Fatal(err)
	}
	fs.mu.Lock()
	got := fs.writes
	fs.mu.Unlock()
	if len(got) != 1 || got[0] != nightViewPath+"=257" {
		t.Fatalf("writes %q", got)
	}

	fs.mu.Lock()
	fs.writeErr = 5
	fs.mu.Unlock()
	var ce *ControlError
	if err := cs.Write(context.Background(), 0xB2, NightViewMode, 0); !errors.As(err, &ce) || ce.Code != 5 {
		t.Fatalf("error code: %v", err)
	}
	if err := cs.Write(context.Background(), 0xB2, NightViewMode, 3); err == nil {
		t.Fatal("bad value sent")
	}
	if err := cs.Write(context.Background(), 0xB2, Setting{}, 0); err == nil {
		t.Fatal("empty setting sent")
	}
}

func TestControlNoAck(t *testing.T) {
	old := ctlAckWait
	ctlAckWait = 100 * time.Millisecond
	defer func() { ctlAckWait = old }()
	_, cs := newFakeServer(t, func(fs *fakeServer) { fs.dropRequests = true })
	if _, err := cs.ReadProWritable(context.Background(), 0xA1); !errors.Is(err, ErrNoAck) {
		t.Fatalf("err %v", err)
	}
}

func TestControlDevice(t *testing.T) {
	_, cs := newFakeServer(t)
	if _, err := cs.Device("DUP"); err == nil {
		t.Error("two devices accepted")
	}
	if _, err := cs.Device("NONE"); err == nil {
		t.Error("missing device accepted")
	}
	cs.Close()
	if _, err := cs.ReadProWritable(context.Background(), 0xA1); !errors.Is(err, ErrControlClosed) {
		t.Errorf("closed: %v", err)
	}
}
