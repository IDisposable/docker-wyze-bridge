package gwell

import "testing"

func TestMTPLanAddr(t *testing.T) {
	for want, set := range map[string][6]byte{ // port, IP
		"192.168.7.21:51850": {0x8a, 0xca, 192, 168, 7, 21},
		"10.1.2.3:256":       {0, 1, 10, 1, 2, 3},
		"<nil>":              {},
	} {
		b := make([]byte, 0x68)
		copy(b[0x5A:], set[:2])
		copy(b[0x64:], set[2:])
		if got := mtpLanAddr(b).String(); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	b := make([]byte, 0x68)
	copy(b[0x5A:], []byte{0x8a, 0xca})
	copy(b[0x64:], []byte{203, 0, 113, 5})
	if got := mtpLanAddr(b); got != nil {
		t.Errorf("public address %s accepted", got)
	}
}
