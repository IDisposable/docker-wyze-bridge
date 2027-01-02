package gwell

import (
	"net"
	"strings"
	"testing"
	"time"
)

// detectSession is a session whose server sends the probe back, which is a
// 0xB9 frame, or stays silent.
func detectSession(t *testing.T, answer, full bool) *Session {
	t.Helper()
	srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	conn, err := net.Dial("udp4", srv.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if answer {
		done := make(chan struct{})
		t.Cleanup(func() { srv.Close(); <-done })
		go func() {
			defer close(done)
			buf := make([]byte, 2048)
			n, from, err := srv.ReadFromUDP(buf)
			if err == nil {
				srv.WriteToUDP(buf[:n], from)
			}
		}()
	}
	s := NewSession(SessionConfig{Token: &AccessToken{}, CameraLanIP: "127.0.0.1", FullDetectWait: full})
	s.conn = conn
	s.certResult = &CertifyResult{SessionKey: NewRC5Key(make([]byte, 16))}
	return s
}

func TestNetworkDetectWait(t *testing.T) {
	old := detectWait
	detectWait = 600 * time.Millisecond
	t.Cleanup(func() { detectWait = old })

	for _, tc := range []struct {
		name         string
		answer, full bool
		cut          bool
	}{
		{"answer ends the wait", true, false, true},
		{"full wait ignores the answer", true, true, false},
		{"no answer", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := detectSession(t, tc.answer, tc.full)
			start := time.Now()
			s.networkDetect()
			took := time.Since(start)
			if s.CutDetectWait() != tc.cut {
				t.Errorf("cut = %v, want %v", s.CutDetectWait(), tc.cut)
			}
			if tc.cut && took >= detectWait {
				t.Errorf("took %s, want less than %s", took, detectWait)
			}
			if !tc.cut && (took < detectWait || took > 3*detectWait) {
				t.Errorf("took %s, want about %s", took, detectWait)
			}
		})
	}
}

// A reply that is shorter than a frame header is no answer.
func TestCertify_ShortReply(t *testing.T) {
	srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("udp4", srv.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	done := make(chan struct{})
	defer func() { srv.Close(); <-done }()
	go func() {
		defer close(done)
		_, from, err := srv.ReadFromUDP(make([]byte, 2048))
		if err != nil {
			return
		}
		for _, n := range []int{0, 1, FrameHeaderSize - 1} {
			srv.WriteToUDP(make([]byte, n), from)
		}
	}()
	token, err := ParseAccessToken("1", strings.Repeat("ab", 64))
	if err != nil {
		t.Fatal(err)
	}
	s := NewSession(SessionConfig{Token: token})
	s.conn = conn
	if err := s.certify(); err == nil || s.certResult != nil {
		t.Errorf("certify = %v, result %v, want an error and no result", err, s.certResult)
	}
}
