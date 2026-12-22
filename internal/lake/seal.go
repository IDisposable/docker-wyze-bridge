package lake

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/binary"
	"fmt"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

const (
	sealRounds     = 1000
	sealKeySize    = 16
	sealIVSize     = 12
	sealHeaderSize = 10
)

// sealer encrypts data stream payloads as the Agora Web SDK does with
// encryptDataStream on.
type sealer struct {
	aead cipher.AEAD
	iv   []byte
	seq  uint16
}

func newSealer(s *wyzeapi.LakeSession) (*sealer, error) {
	material, err := pbkdf2.Key(sha256.New, s.AppID+s.Channel+s.Key, s.Salt, sealRounds, sealKeySize+sealIVSize)
	if err != nil {
		return nil, fmt.Errorf("data stream key: %w", err)
	}
	block, err := aes.NewCipher(material[:sealKeySize])
	if err != nil {
		return nil, fmt.Errorf("data stream key: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("data stream key: %w", err)
	}
	return &sealer{aead: aead, iv: material[sealKeySize:]}, nil
}

// seal returns the header and the encrypted payload. The protocol uses one IV
// for the whole session. It is not safe for concurrent use.
func (s *sealer) seal(plain []byte) []byte {
	var sum uint16
	for _, b := range plain {
		sum += uint16(b)
	}

	// 4 bytes of server time stay 0.
	out := make([]byte, sealHeaderSize, sealHeaderSize+len(plain)+2*aes.BlockSize)
	binary.BigEndian.PutUint16(out[4:], s.seq)
	binary.BigEndian.PutUint16(out[6:], uint16(len(plain)))
	binary.BigEndian.PutUint16(out[8:], sum)
	s.seq++

	padded := make([]byte, len(plain)+aes.BlockSize-len(plain)%aes.BlockSize)
	copy(padded, plain)
	return s.aead.Seal(out, s.iv, padded, binary.LittleEndian.AppendUint16(nil, sum))
}
