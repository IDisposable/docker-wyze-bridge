package onvif

import (
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	usernameTokenClockSkew    = 5 * time.Minute
	usernameTokenNonceMinSize = 16
	usernameTokenNonceMaxSize = 64
	usernameTokenReplayLimit  = 10_000
	usernameTokenPruneEvery   = time.Minute
)

// preAuthOps are the operations the ONVIF core spec lets a client call
// before it authenticates, so it can learn the clock and the services.
var preAuthOps = map[string]bool{
	"GetSystemDateAndTime":   true,
	"GetCapabilities":        true,
	"GetServices":            true,
	"GetServiceCapabilities": true,
	"GetHostname":            true,
	"GetWsdlUrl":             true,
	"GetEndpointReference":   true,
}

type nonceCache struct {
	mu      sync.Mutex
	seen    map[string]time.Time
	pruneAt time.Time
}

func (c *nonceCache) use(nonce []byte, expires, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.seen == nil {
		c.seen = make(map[string]time.Time)
	}
	if !now.Before(c.pruneAt) {
		for key, expiry := range c.seen {
			if !expiry.After(now) {
				delete(c.seen, key)
			}
		}
		c.pruneAt = now.Add(usernameTokenPruneEvery)
	}

	key := string(nonce)
	if expiry, ok := c.seen[key]; ok && expiry.After(now) {
		return false
	}
	if !expires.After(now) || len(c.seen) >= usernameTokenReplayLimit {
		return false
	}
	c.seen[key] = expires
	return true
}

func constEq(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// authorized checks a WS-Security UsernameToken (PasswordDigest or
// PasswordText) or HTTP Basic credentials. With no user configured
// every request passes.
func authorized(user, pass string, hdr *node, r *http.Request, nonces *nonceCache) bool {
	if user == "" {
		return true
	}
	if u, p, ok := r.BasicAuth(); ok {
		return constEq(u, user) && constEq(p, pass)
	}
	tok := hdr.find("UsernameToken")
	if tok == nil {
		return false
	}
	if !constEq(tok.child("Username").value(), user) {
		return false
	}
	pw := tok.child("Password")
	if pw == nil {
		return false
	}
	if strings.HasSuffix(pw.attr("Type"), "#PasswordText") {
		return constEq(pw.value(), pass)
	}
	nonce, err := base64.StdEncoding.DecodeString(tok.child("Nonce").value())
	if err != nil {
		return false
	}
	if len(nonce) < usernameTokenNonceMinSize || len(nonce) > usernameTokenNonceMaxSize {
		return false
	}
	created := tok.child("Created").value()
	createdAt, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return false
	}
	now := time.Now()
	if createdAt.Before(now.Add(-usernameTokenClockSkew)) || createdAt.After(now.Add(usernameTokenClockSkew)) {
		return false
	}
	h := sha1.New()
	h.Write(nonce)
	h.Write([]byte(created))
	h.Write([]byte(pass))
	if !constEq(pw.value(), base64.StdEncoding.EncodeToString(h.Sum(nil))) {
		return false
	}
	return nonces != nil && nonces.use(nonce, createdAt.Add(usernameTokenClockSkew), now)
}

// uuidNamespace is the name-space UUID for device UUIDs (RFC 4122 v5).
var uuidNamespace = [16]byte{
	0x6b, 0x2f, 0x1e, 0x0a, 0x53, 0x7c, 0x4d, 0x0e,
	0x9a, 0x51, 0x3c, 0x77, 0x0f, 0x8e, 0x21, 0x5d,
}

// deviceUUID is the stable endpoint UUID for a camera MAC: the same
// MAC gives the same UUID on every start and every host.
func deviceUUID(mac string) string {
	h := sha1.New()
	h.Write(uuidNamespace[:])
	h.Write([]byte(normalizeMAC(mac)))
	var u [16]byte
	copy(u[:], h.Sum(nil))
	u[6] = u[6]&0x0f | 0x50
	u[8] = u[8]&0x3f | 0x80
	return formatUUID(u)
}

// randomUUID is a v4 UUID for WS-Discovery message IDs.
func randomUUID() string {
	var u [16]byte
	_, _ = rand.Read(u[:])
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	return formatUUID(u)
}

func formatUUID(u [16]byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

// normalizeMAC returns the 12 lowercase hex digits of mac.
func normalizeMAC(mac string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(mac) {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SubMAC is the MAC of the second device of a camera, the one for its
// substream. It differs from mac in the locally administered bit. A client
// takes two devices with one MAC as the same camera.
func SubMAC(mac string) string {
	b, _ := hex.DecodeString(strings.ReplaceAll(colonMAC(mac), ":", ""))
	b[0] ^= 0x02
	return strings.ToUpper(hex.EncodeToString(b))
}

// LensMAC is the MAC of the device for one lens of a camera, as SubMAC is
// for the substream.
func LensMAC(mac string, lens int) string {
	b, _ := hex.DecodeString(strings.ReplaceAll(colonMAC(mac), ":", ""))
	b[0] ^= 0x02 | byte(lens)<<2
	return strings.ToUpper(hex.EncodeToString(b))
}

// colonMAC formats a MAC as aa:bb:cc:dd:ee:ff. A value that is not
// 12 hex digits gives a locally administered MAC derived from it.
func colonMAC(mac string) string {
	m := normalizeMAC(mac)
	if len(m) != 12 {
		sum := sha1.Sum([]byte(mac))
		sum[0] = sum[0]&0xfe | 0x02
		m = hex.EncodeToString(sum[:6])
	}
	parts := make([]string, 6)
	for i := range parts {
		parts[i] = m[i*2 : i*2+2]
	}
	return strings.Join(parts, ":")
}
