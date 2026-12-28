package gwell

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"
)

func TestUserDataFrame(t *testing.T) {
	key := NewRC5Key([]byte("0123456789abcdef"))
	msg := `{"cmd":8,"stop":1}`
	f := buildUserData([]byte(msg), 0x11223344, key)

	if got := hex.EncodeToString(f[:4]); got != "02022600" || len(f) != 0x26 {
		t.Fatalf("header %s, %d bytes", got, len(f))
	}
	// 34 bytes after the header: four blocks, and two clear bytes.
	if string(f[36:]) != "1}" {
		t.Errorf("the rest is not clear: %q", f[36:])
	}
	if parseUserData(f) != nil {
		t.Error("the frame is not encrypted")
	}

	DecryptMTPPayload(f, key, "CTRL")
	if got := hex.EncodeToString(f[4:20]); got != "ffffff8800021a000100000044332211" {
		t.Errorf("clear header %s", got)
	}
	if got := string(parseUserData(f)); got != msg {
		t.Errorf("message %q", got)
	}
}

func TestParseUserDataBad(t *testing.T) {
	// The time has a byte with the value of '{'.
	hdr := []byte{2, 2, 0, 0, 0xFF, 0xFF, 0xFF, 0x88, 0, 2, 0xFF, 0xFF, 1, 0, 0, 0, 0x11, '{', 0x22, 0x33}
	good := append(bytes.Clone(hdr), "{}"...)
	if got := parseUserData(good); string(got) != "{}" {
		t.Errorf("a length past the end: %q", got)
	}
	packet := bytes.Clone(good)
	packet[9] = 1
	size := bytes.Clone(good)
	size[10], size[11] = 8, 0
	for name, f := range map[string][]byte{
		"empty":   nil,
		"short":   good[:11],
		"no JSON": hdr,
		"type":    append([]byte{4}, good[1:]...),
		"packet":  packet,
		"size":    size,
		"text":    append(bytes.Clone(hdr), "ok"...),
	} {
		if got := parseUserData(f); got != nil {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestSendUserData(t *testing.T) {
	s := NewSession(SessionConfig{})
	for range userDataBacklog {
		if err := s.SendUserData([]byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SendUserData([]byte("{}")); !errors.Is(err, ErrNotStreaming) {
		t.Errorf("full queue: %v", err)
	}
	sent := 0
	s.mtpRC5Ctx = NewRC5Key(make([]byte, 16))
	s.ctrlKCP = NewKCPConn(1, func(data []byte, size int) {
		for b := data[:size]; len(b) >= IKCP_OVERHEAD; {
			sent++
			b = b[IKCP_OVERHEAD+int(le32(b[20:])):]
		}
	})
	s.ctrlKCP.NoDelay(0, 5, 10, 1)
	s.ctrlKCP.Update(1)
	s.flushUserData()
	if sent != userDataBacklog || len(s.userData) != 0 {
		t.Errorf("sent %d, %d in the queue", sent, len(s.userData))
	}
	if err := s.SendUserData(make([]byte, userDataMaxLen+1)); err == nil {
		t.Error("a long message is not refused")
	}
	_ = s.Close()
	if err := s.SendUserData([]byte("{}")); !errors.Is(err, ErrNotStreaming) {
		t.Errorf("closed session: %v", err)
	}
}
