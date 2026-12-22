// Package lake joins a Wyze Lake camera's Agora RTC channel. It does the
// signaling only: the Agora gateway speaks standard WebRTC under its own
// protocol, so go2rtc receives the media. DOCS/LAKE_RESEARCH.md describes the
// protocol.
package lake

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"math"
	"strconv"
)

// object is a JSON object. The gateway's messages are loosely typed: ids and
// numbers come as numbers or strings.
type object = map[string]any

func obj(v any) object {
	o, _ := v.(map[string]any)
	return o
}

func array(v any) []any {
	a, _ := v.([]any)
	return a
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// num reads a whole number, or 0.
func num(v any) int64 {
	switch n := v.(type) {
	case float64:
		if n == math.Trunc(n) {
			return int64(n)
		}
	case int:
		return int64(n)
	case int64:
		return n
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

// message is one gateway websocket message.
type message struct {
	ID     string
	Type   string
	Result string
	Code   int64
	Body   object
}

func (m *message) UnmarshalJSON(raw []byte) error {
	var data object
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	m.ID = str(data["_id"])
	m.Type = str(data["_type"])
	m.Result = str(data["_result"])
	m.Body = obj(data["_message"])
	for _, code := range []any{data["error_code"], m.Body["error_code"], m.Body["code"]} {
		if m.Code = num(code); m.Code != 0 {
			break
		}
	}
	return nil
}

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}
