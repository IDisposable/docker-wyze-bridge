package gwell

import (
	"bytes"
	"encoding/binary"
	"errors"
	"log"
	"time"
)

// User data: a JSON message between the client and the camera on the
// control KCP channel of a session that streams.
//
//	[0] 0x02  [1] 0x02  [2:4] length of the frame
//	[4:]      RC5 with the media key, in blocks of 8 bytes; a shorter
//	          rest stays clear
//
// In clear, [4:] is:
//
//	[0:4] FF FF FF 88  [4] 0  [5] 0x02  [6:8] length of what follows
//	[8] 0x01  [9:12] 0  [12:16] time in ms, low 32 bits  [16:] the JSON
const (
	userDataFrame   = 0x02
	userDataPacket  = 0x02
	userDataHdrLen  = 4 + 8 + 8
	userDataMaxLen  = 1024
	userDataBacklog = 8
)

var userDataMagic = []byte{0xFF, 0xFF, 0xFF, 0x88}

// ErrNotStreaming is a message for a session that has ended, or that does
// not take more messages now.
var ErrNotStreaming = errors.New("the session does not stream")

// SendUserData queues a JSON message for the camera. The stream loop sends
// it, so call it only after SessionConfig.OnStreaming.
func (s *Session) SendUserData(msg []byte) error {
	if len(msg) > userDataMaxLen {
		return errors.New("user data is too long")
	}
	if s.isClosed() {
		return ErrNotStreaming
	}
	select {
	case s.userData <- bytes.Clone(msg):
		return nil
	default:
		return ErrNotStreaming
	}
}

// flushUserData sends the queued messages.
func (s *Session) flushUserData() {
	for {
		select {
		case msg := <-s.userData:
			s.ctrlKCP.Send(buildUserData(msg, uint32(time.Now().UnixMilli()), s.mtpRC5Ctx))
			s.ctrlKCP.Flush()
		default:
			return
		}
	}
}

// logUserData logs the camera's reply in a decrypted control frame. A held
// move gets the same reply many times; it is logged once.
func (s *Session) logUserData(frame []byte) {
	if js := parseUserData(frame); js != nil && !bytes.Equal(js, s.lastUserData) {
		s.lastUserData = bytes.Clone(js)
		log.Printf("%s camera reply: %q", s.prefix, js)
	}
}

func buildUserData(msg []byte, ms uint32, key *RC5Key) []byte {
	f := make([]byte, userDataHdrLen, userDataHdrLen+len(msg))
	f[0], f[1] = userDataFrame, 0x02
	binary.LittleEndian.PutUint16(f[2:], uint16(userDataHdrLen+len(msg)))
	copy(f[4:], userDataMagic)
	f[9] = userDataPacket
	binary.LittleEndian.PutUint16(f[10:], uint16(8+len(msg)))
	f[12] = 0x01
	binary.LittleEndian.PutUint32(f[16:], ms)
	f = append(f, msg...)
	for b := f[4:]; len(b) >= 8; b = b[8:] {
		key.EncryptBlock(b[:8])
	}
	return f
}

// parseUserData is the JSON of a decrypted frame, or nil.
func parseUserData(f []byte) []byte {
	if len(f) <= userDataHdrLen || f[0] != userDataFrame || !bytes.Equal(f[4:8], userDataMagic) || f[9] != userDataPacket {
		return nil
	}
	end := min(len(f), 12+int(le16(f[10:])))
	if end <= userDataHdrLen || f[userDataHdrLen] != '{' {
		return nil
	}
	return f[userDataHdrLen:end]
}
