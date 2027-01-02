package gwell

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// A ControlSession is a Gwell session that sends settings, never video.
// The P2P server answers settings traffic only on the account's newest
// session, so a caller opens one when it needs it and closes it soon.
// Requests from many goroutines can run on it at once: every reply
// carries the sqnum of the frame it answers.

// ErrNoAck is a request the server did not ACK. The session is no
// longer the account's newest, so the caller opens a new one.
var ErrNoAck = errors.New("gwell control: no ACK (session superseded)")

// ErrNoReply is a request that was ACKed but got no reply in time.
var ErrNoReply = errors.New("gwell control: no reply")

// ErrNoDevice is a camera the session's device list does not name
// exactly once.
var ErrNoDevice = errors.New("gwell control: device not on the account")

// ErrControlClosed is a request on a closed session.
var ErrControlClosed = errors.New("gwell control: session closed")

// ControlError is an error code in a 0xB8 or 0xAF.
type ControlError struct {
	Op   string
	Code int
}

func (e *ControlError) Error() string {
	return fmt.Sprintf("gwell control: %s error code %d", e.Op, e.Code)
}

// ControlConfig configures OpenControl.
type ControlConfig struct {
	Token      *AccessToken
	ServerAddr string
	// Timeout bounds connect, certify and initInfo together.
	Timeout time.Duration
}

// ControlSession is an open control session.
type ControlSession struct {
	conn      net.Conn
	routingID uint64
	termID    uint64
	sessKey   *RC5Key
	pwdKey    *RC5Key
	devices   []DeviceInfo

	mu      sync.Mutex
	sqnum   uint32
	pending map[uint32]*ctlWait
	closed  bool

	done chan struct{}
	now  func() time.Time
}

// ctlWait is one request in flight, keyed by the sqnum of the frame.
type ctlWait struct {
	sub   byte
	acked chan struct{}
	reply chan []byte // a decrypted, unzipped reply
	ack   bool
}

// OpenControl runs connect, certify and initInfo, then starts the
// session's reader.
func OpenControl(ctx context.Context, cfg ControlConfig) (*ControlSession, error) {
	if cfg.Token == nil || cfg.ServerAddr == "" {
		return nil, errors.New("gwell control: token and server address are required")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	s := NewSession(SessionConfig{Token: cfg.Token, ServerAddr: cfg.ServerAddr, DeviceName: "control", Discovery: true})
	if err := s.connect(); err != nil {
		return nil, fmt.Errorf("gwell control: connect: %w", err)
	}
	// Closing the socket ends a blocked read in the handshake.
	conn := s.conn
	timer := time.AfterFunc(timeout, func() { conn.Close() })
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	err := s.certify()
	if err == nil {
		err = s.initInfo()
	}
	timedOut := !timer.Stop()
	cancelled := !stop()
	switch {
	case cancelled:
		err = ctx.Err()
	case timedOut:
		err = errors.New("handshake timeout")
	}
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("gwell control: %w", err)
	}
	routingID := s.routingSessionID
	if routingID == 0 {
		routingID = s.certResult.SessionID
	}
	_ = conn.SetReadDeadline(time.Time{})
	cs := newControlSession(conn, routingID, cfg.Token.AccessID, s.certResult.SessionKey, s.pwdKey, s.devices, s.sqnum.Load())
	safe.Go("gwell control read", cs.readLoop, func() { _ = cs.conn.Close() })
	return cs, nil
}

func newControlSession(conn net.Conn, routingID, termID uint64, sessKey, pwdKey *RC5Key, devices []DeviceInfo, sqnum uint32) *ControlSession {
	return &ControlSession{
		conn:      conn,
		routingID: routingID,
		termID:    termID,
		sessKey:   sessKey,
		pwdKey:    pwdKey,
		devices:   append([]DeviceInfo(nil), devices...),
		sqnum:     sqnum,
		pending:   map[uint32]*ctlWait{},
		done:      make(chan struct{}),
		now:       time.Now,
	}
}

// Devices is the account's device list from this session's initInfo.
func (cs *ControlSession) Devices() []DeviceInfo { return cs.devices }

// Device returns the TID of the one listed device named name.
func (cs *ControlSession) Device(name string) (uint64, error) {
	var tid uint64
	n := 0
	for _, d := range cs.devices {
		if d.Name == name {
			tid = d.TID
			n++
		}
	}
	if n != 1 {
		return 0, fmt.Errorf("%w: %d devices named %q", ErrNoDevice, n, name)
	}
	return tid, nil
}

// Done is closed when the session has ended.
func (cs *ControlSession) Done() <-chan struct{} { return cs.done }

// Close ends the session. Requests in flight get ErrControlClosed.
func (cs *ControlSession) Close() {
	cs.conn.Close()
	<-cs.done
}

// ReadProWritable reads the ProWritable data object of device tid and
// returns its JSON.
func (cs *ControlSession) ReadProWritable(ctx context.Context, tid uint64) ([]byte, error) {
	f, err := cs.request(ctx, ctlSubRead, func(sq uint32) []byte {
		return buildReadReq(cs.routingID, sq, tid, ctlLeafProWritable)
	})
	if err != nil {
		return nil, err
	}
	return parseReadResp(f)
}

// Write sets s of device tid to value. The write goes out once and is not
// resent. ErrNoAck and ErrNoReply mean the outcome is not known.
func (cs *ControlSession) Write(ctx context.Context, tid uint64, s Setting, value int) error {
	if s.group == "" || !s.Valid(value) {
		return fmt.Errorf("gwell control: bad value %#x for %q", value, s)
	}
	return cs.write(ctx, tid, s.path(), value)
}

// ResetPosition starts the position reset of device tid, a GW_DUO. The
// reply comes before the motor is done.
func (cs *ControlSession) ResetPosition(ctx context.Context, tid uint64) error {
	return cs.write(ctx, tid, ctlResetPosition, 1)
}

func (cs *ControlSession) write(ctx context.Context, tid uint64, path string, value int) error {
	if tid == 0 || cs.termID == 0 {
		return errors.New("gwell control: missing device or access ID")
	}
	msgID := newMsgID()
	f, err := cs.request(ctx, ctlSubWrite, func(sq uint32) []byte {
		return buildWrite(cs.routingID, sq, cs.termID, msgID, tid, path, value)
	})
	if err != nil {
		return err
	}
	return parseWriteResp(f, msgID)
}

// newMsgID is 31 random bits, never 0.
func newMsgID() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	if v := binary.LittleEndian.Uint32(b[:]) & 0x7fffffff; v != 0 {
		return v
	}
	return 1
}

// request sends the frame build makes for a new sqnum and waits for
// its reply. A request with no ACK by ctlAckWait fails with ErrNoAck.
func (cs *ControlSession) request(ctx context.Context, sub byte, build func(sq uint32) []byte) ([]byte, error) {
	w := &ctlWait{sub: sub, acked: make(chan struct{}), reply: make(chan []byte, 1)}
	cs.mu.Lock()
	if cs.closed {
		cs.mu.Unlock()
		return nil, ErrControlClosed
	}
	sq := cs.sqnum
	cs.sqnum++
	cs.pending[sq] = w
	f := build(sq)
	EncryptFrameMode2(f, cs.sessKey, cs.pwdKey)
	err := cs.send(f)
	cs.mu.Unlock()
	defer func() {
		cs.mu.Lock()
		delete(cs.pending, sq)
		cs.mu.Unlock()
	}()
	if err != nil {
		return nil, fmt.Errorf("gwell control: send: %w", err)
	}

	ackTimer := time.NewTimer(ctlAckWait)
	defer ackTimer.Stop()
	acked := w.acked
	for {
		select {
		case r := <-w.reply:
			return r, nil
		case <-acked:
			acked = nil
			ackTimer.Stop()
		case <-ackTimer.C:
			return nil, ErrNoAck
		case <-ctx.Done():
			if acked == nil {
				return nil, ErrNoReply
			}
			return nil, ctx.Err()
		case <-cs.done:
			return nil, ErrControlClosed
		}
	}
}

// ctlAckWait is how long the server has to ACK a request. Its ACK
// comes within a round trip; a superseded session gets none.
var ctlAckWait = 3 * time.Second

// send writes one datagram. The caller holds cs.mu.
func (cs *ControlSession) send(b []byte) error {
	_ = cs.conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, err := cs.conn.Write(b)
	return err
}

func (cs *ControlSession) sendLocked(b []byte) {
	cs.mu.Lock()
	_ = cs.send(b)
	cs.mu.Unlock()
}

// readLoop owns the socket's reads until it is closed.
func (cs *ControlSession) readLoop() {
	defer close(cs.done)
	defer func() {
		cs.mu.Lock()
		cs.closed = true
		cs.mu.Unlock()
	}()
	reasm := newReassembler()
	buf := make([]byte, 65536)
	for {
		n, err := cs.conn.Read(buf)
		if err != nil {
			return
		}
		d := append([]byte(nil), buf[:n]...)
		switch {
		case n > ctlHdrLen && d[0] == ctlProtoFrag && d[1] == ctlFragData:
			fr, err := parseFragment(d)
			if err != nil {
				continue
			}
			var k [2]byte
			_, _ = rand.Read(k[:])
			cs.sendLocked(buildFragAck(fr, binary.LittleEndian.Uint16(k[:])))
			if f := reasm.add(fr, cs.now()); f != nil {
				cs.onFrame(f)
			}
		case n >= ctlHdrLen && d[0] == ctlProtoRouted && int(le16(d[2:])) == n:
			cs.onFrame(d)
		}
	}
}

// onFrame handles one whole, encrypted routed frame.
func (cs *ControlSession) onFrame(f []byte) {
	if len(f) < ctlHdrLen || f[0] != ctlProtoRouted || int(le16(f[2:])) != len(f) {
		return
	}
	flags := le32(f[20:])
	if (flags>>16)&3 != 2 {
		return
	}
	chkOK := DecryptFrameMode2(f, cs.sessKey, cs.pwdKey)
	if le64(f[4:]) != cs.routingID || (flags&ctlFlagResp == 0 && !chkOK) {
		return
	}
	sub, own := f[1], le32(f[12:])

	if flags&ctlFlagAck != 0 {
		// [12:16] is the sqnum of our frame.
		if len(f) < 28 {
			return
		}
		cs.mu.Lock()
		w := cs.pending[own]
		if w != nil && w.sub == sub && !w.ack {
			w.ack = true
			close(w.acked)
		}
		cs.mu.Unlock()
		return
	}
	if sub != ctlSubReadResp && sub != ctlSubWriteResp {
		return
	}
	if ackRequired(flags) {
		ack := buildAck(sub, cs.routingID, own)
		EncryptFrameMode2(ack, cs.sessKey, cs.pwdKey)
		cs.sendLocked(ack)
	}
	if flags&ctlFlagResp == 0 {
		return
	}
	uf, err := unzipFrame(f)
	if err != nil {
		return
	}
	cs.mu.Lock()
	w := cs.pending[le32(f[16:])]
	cs.mu.Unlock()
	if w != nil && w.sub+1 == sub {
		select {
		case w.reply <- uf:
		default:
		}
	}
}
