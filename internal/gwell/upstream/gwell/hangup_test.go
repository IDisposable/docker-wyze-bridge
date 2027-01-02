package gwell

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

// hangUpSession is a session with a server at srv, as calling leaves it.
func hangUpSession(t *testing.T) (s *Session, srv *net.UDPConn) {
	t.Helper()
	listen := func() *net.UDPConn {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	srv = listen()
	s = NewSession(SessionConfig{Token: &AccessToken{AccessID: 0x1122}})
	s.certResult = &CertifyResult{SessionKey: NewRC5Key(make([]byte, 16))}
	s.routingSessionID = 0x3344
	s.targetDev.TID = 0x5566
	s.linkID = 0xCAFE0001
	s.pc = listen()
	s.serverUDPAddr = srv.LocalAddr().(*net.UDPAddr)
	return s, srv
}

// The camera gets the message before the sockets close.
func TestCloseHangsUp(t *testing.T) {
	s, srv := hangUpSession(t)
	s.called.Store(true)
	start := time.Now()
	_ = s.Close()
	_ = s.Close()
	if took := time.Since(start); took > time.Second {
		t.Errorf("Close took %s", took)
	}

	var first []byte
	buf := make([]byte, 2048)
	for i := range hangUpSends {
		srv.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, err := srv.Read(buf)
		if err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
		if first == nil {
			first = bytes.Clone(buf[:n])
		} else if !bytes.Equal(first, buf[:n]) {
			t.Error("the repeated message is not the same")
		}
	}
	srv.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := srv.Read(buf); err == nil {
		t.Error("the second Close sent a message too")
	}

	f, mode := TryDecrypt(first, len(first), s.certResult.SessionKey, s.pwdKey)
	if f == nil || len(f) != 76 || f[1] != SubTypeNetworkDetect {
		t.Fatalf("frame %x (%s)", f, mode)
	}
	le := binary.LittleEndian
	if le.Uint32(f[24:]) != 1 || le.Uint64(f[28:]) != 0x5566 || le.Uint64(f[36:]) != 0x1122 || f[52] != 0 ||
		le.Uint32(f[56:]) != 0xCAFE0001 || le.Uint32(f[60:]) != 0xCAFE0001 || le.Uint32(f[64:]) != hangUpNormal {
		t.Errorf("frame %x", f)
	}
}

// A session that did not call the camera has nothing to end.
func TestCloseWithoutCall(t *testing.T) {
	s, srv := hangUpSession(t)
	_ = s.Close()
	srv.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if n, err := srv.Read(make([]byte, 2048)); err == nil {
		t.Errorf("got %d bytes, want none", n)
	}
}
