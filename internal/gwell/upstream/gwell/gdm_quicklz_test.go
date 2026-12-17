package gwell

import (
	"bytes"
	"testing"
)

// The vectors below were derived by hand from the decompiled decoder
// (FUN_00188f08), not produced by this decoder.
//
// hash("abc") at level 2: x = 0x636261,
// ((x>>9) ^ (x>>13) ^ x) & 0x7ff = (0x31B1 ^ 0x31B ^ 0x636261) & 0x7ff = 0xCB.
func TestGDMQLZHashABC(t *testing.T) {
	if h := gdmQLZHash3([]byte("abc"), 0); h != 0xCB {
		t.Fatalf("hash = %#x", h)
	}
}

// Short-form match: 4 literals, an 8-byte match of position 0
// (bits 2-4 = 8-2 = 6), 4 literals via the fast path, 8 tail literals.
func TestGDMQLZShortMatch(t *testing.T) {
	src := []byte{
		0x09, 25, 24, // short header: compressed, csize 25, dsize 24
		0x10, 0x00, 0x00, 0x80, // cword: bit4 = match, sentinel bit31
		'a', 'b', 'c', 'd',
		0x78, 0x19, // 0xCB<<5 | 6<<2 | 0 = 0x1978
		'W', 'X', 'Y', 'Z',
		'1', '2', '3', '4', '5', '6', '7', '8',
	}
	got, err := gdmQLZDecompress(src)
	if err != nil {
		t.Fatal(err)
	}
	if want := "abcdabcdabcdWXYZ12345678"; string(got) != want {
		t.Fatalf("got %q", got)
	}
}

// Long-form match: bits 2-4 are zero, so the length is the raw third
// byte (16), with no +2. A +2 decoder would overrun and fail.
func TestGDMQLZLongMatch(t *testing.T) {
	src := []byte{
		0x09, 24, 30,
		0x10, 0x00, 0x00, 0x80,
		'a', 'b', 'c', 'd',
		0x60, 0x19, 16, // 0xCB<<5 = 0x1960, length byte 16
		'0', '1', '2', '3', '4', '5', '6', '7', '8', '9',
	}
	got, err := gdmQLZDecompress(src)
	if err != nil {
		t.Fatal(err)
	}
	want := "abcd" + "abcdabcdabcdabcd" + "0123456789"
	if string(got) != want {
		t.Fatalf("got %q", got)
	}
}

func TestGDMQLZStoredLongHeader(t *testing.T) {
	src := []byte{0x02, 14, 0, 0, 0, 5, 0, 0, 0, 'h', 'e', 'l', 'l', 'o'}
	got, err := gdmQLZDecompress(src)
	if err != nil || !bytes.Equal(got, []byte("hello")) {
		t.Fatalf("got %q err %v", got, err)
	}
}

func TestGDMQLZRejectsBadInput(t *testing.T) {
	// Match referencing an empty hash slot.
	bad := []byte{
		0x09, 25, 24,
		0x01, 0x00, 0x00, 0x80,
		0x78, 0x19, 'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i', 'j', 'k', 'l', 'm', 'n', 'o', 'p',
	}
	if _, err := gdmQLZDecompress(bad); err == nil {
		t.Fatal("dangling match accepted")
	}
	// Truncated (csize disagrees with buffer).
	if _, err := gdmQLZDecompress([]byte{0x09, 30, 24, 0, 0}); err == nil {
		t.Fatal("truncated accepted")
	}
}
