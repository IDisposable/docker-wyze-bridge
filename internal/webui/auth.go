package webui

import (
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
)

// haIngressPeer is the address of the Home Assistant Supervisor ingress
// gateway. Home Assistant authenticates the user before it proxies a
// request to the add-on.
const haIngressPeer = "172.30.32.2"

// AuthMiddleware provides Basic Auth and Bearer token authentication.
type AuthMiddleware struct {
	enabled  bool
	username string
	password string
	apiKey   string // for Bearer token access
	ingress  string // trusted ingress peer IP; empty disables the bypass
}

// NewAuthMiddleware creates a new auth middleware.
func NewAuthMiddleware(enabled bool, username, password, apiKey string) *AuthMiddleware {
	return &AuthMiddleware{
		enabled:  enabled,
		username: username,
		password: password,
		apiKey:   apiKey,
	}
}

// TrustHAIngress accepts requests from the Supervisor ingress gateway
// without credentials.
func (a *AuthMiddleware) TrustHAIngress() {
	a.ingress = haIngressPeer
}

// fromIngress reports whether r came through the trusted ingress peer.
// The TCP peer address is the check: with host_network any LAN client
// can send X-Ingress-Path, but not from the Supervisor's address.
func (a *AuthMiddleware) fromIngress(r *http.Request) bool {
	if a.ingress == "" || r.Header.Get("X-Ingress-Path") == "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return host == a.ingress
}

// Wrap wraps an HTTP handler with authentication.
func (a *AuthMiddleware) Wrap(handler http.HandlerFunc) http.HandlerFunc {
	if !a.enabled {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if a.fromIngress(r) {
			handler(w, r)
			return
		}

		// Check Bearer token first
		if a.apiKey != "" {
			bearer := r.Header.Get("Authorization")
			if len(bearer) > 7 && bearer[:7] == "Bearer " {
				token := bearer[7:]
				if subtle.ConstantTimeCompare([]byte(token), []byte(a.apiKey)) == 1 {
					handler(w, r)
					return
				}
			}
		}

		// Fall back to Basic Auth
		user, pass, ok := r.BasicAuth()
		if !ok ||
			subtle.ConstantTimeCompare([]byte(user), []byte(a.username)) != 1 ||
			subtle.ConstantTimeCompare([]byte(pass), []byte(a.password)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="Wyze Bridge"`)
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		handler(w, r)
	}
}
