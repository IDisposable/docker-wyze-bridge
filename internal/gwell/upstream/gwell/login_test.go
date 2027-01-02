package gwell

import (
	"encoding/binary"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// On a shared login, the answer that the server repeats for another camera is
// no answer to this one.
func TestSharedLoginRefused(t *testing.T) {
	old := sharedCallWait
	sharedCallWait = 300 * time.Millisecond
	t.Cleanup(func() { sharedCallWait = old })

	srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	l := &Login{
		cert:      &CertifyResult{SessionKey: NewRC5Key(make([]byte, 16))},
		routingID: 0x3344,
		devices:   []DeviceInfo{{TID: 1, Name: "first"}, {TID: 2, Name: "second"}},
		sqnum:     new(atomic.Uint32),
	}
	l.sqnum.Store(40)

	other := make([]byte, 200)
	other[0], other[1] = 0x7E, 0xA3
	binary.LittleEndian.PutUint16(other[2:], uint16(len(other)))
	binary.LittleEndian.PutUint64(other[4:], l.routingID)
	binary.LittleEndian.PutUint32(other[20:], 2<<16)
	binary.LittleEndian.PutUint32(other[mtpResLinkID:], 0) // never a link ID
	InitChkval(other)
	EncryptFrameMode2(other, l.cert.SessionKey, NewPasswordKey())
	if f, _ := TryDecrypt(other, len(other), l.cert.SessionKey, NewPasswordKey()); f == nil || f[1] != 0xA3 {
		t.Fatal("the test frame is not valid")
	}

	subs := make(chan byte, 10)
	done := make(chan struct{})
	t.Cleanup(func() { srv.Close(); <-done })
	go func() {
		defer close(done)
		buf := make([]byte, 2048)
		for {
			n, from, err := srv.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if f, _ := TryDecrypt(buf, n, l.cert.SessionKey, NewPasswordKey()); f != nil {
				subs <- f[1]
			}
			for range 30 {
				srv.WriteToUDP(other, from)
				time.Sleep(20 * time.Millisecond)
			}
		}
	}()

	cfg := SessionConfig{Token: &AccessToken{}, ServerAddr: srv.LocalAddr().String(), DeviceName: "second", Login: l}
	if err := NewSession(cfg).Run("second"); !errors.Is(err, ErrLoginRefused) {
		t.Errorf("Run = %v, want ErrLoginRefused", err)
	}
	for _, want := range []byte{SubTypeHeartbeat, SubTypeCalling} {
		if sub := <-subs; sub != want {
			t.Errorf("message %#x, want %#x and no handshake", sub, want)
		}
	}
	if n := l.sqnum.Load(); n != 42 {
		t.Errorf("next sqnum %d, want 42", n)
	}

	// A server that is silent.
	srv.Close()
	start := time.Now()
	if err := NewSession(cfg).Run("second"); !errors.Is(err, ErrLoginRefused) {
		t.Errorf("silent server: %v, want ErrLoginRefused", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("silent server: gave up after %s", took)
	}

	cfg.DeviceName = "new"
	if err := NewSession(cfg).Run("new"); !errors.Is(err, ErrLoginRefused) {
		t.Errorf("camera not in the list: %v, want ErrLoginRefused", err)
	}
}
