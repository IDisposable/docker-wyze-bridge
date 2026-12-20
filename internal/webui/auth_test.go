package webui

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAuthMiddleware_Disabled(t *testing.T) {
	auth := NewAuthMiddleware(false, "user", "pass", "")
	handler := auth.Wrap(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("disabled auth should pass through, got %d", w.Code)
	}
}

func TestAuthMiddleware_BasicAuth(t *testing.T) {
	auth := NewAuthMiddleware(true, "admin", "secret", "")
	handler := auth.Wrap(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// No auth
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("no auth should be 401, got %d", w.Code)
	}

	// Wrong creds
	req = httptest.NewRequest("GET", "/", nil)
	req.SetBasicAuth("admin", "wrong")
	w = httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("wrong creds should be 401, got %d", w.Code)
	}

	// Correct creds
	req = httptest.NewRequest("GET", "/", nil)
	req.SetBasicAuth("admin", "secret")
	w = httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("correct creds should be 200, got %d", w.Code)
	}
}

func TestAuthMiddleware_BearerToken(t *testing.T) {
	auth := NewAuthMiddleware(true, "admin", "secret", "my-api-key")
	handler := auth.Wrap(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// Correct bearer
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer my-api-key")
	w := httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("correct bearer should be 200, got %d", w.Code)
	}

	// Wrong bearer
	req = httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer wrong-key")
	w = httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("wrong bearer should be 401, got %d", w.Code)
	}
}

func TestAuthMiddleware_HAIngress(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }

	tests := []struct {
		name   string
		trust  bool
		remote string
		header string
		want   int
	}{
		{"ingress peer with header", true, "172.30.32.2:41234", "/api/hassio_ingress/abc", http.StatusOK},
		{"ingress peer without header", true, "172.30.32.2:41234", "", http.StatusUnauthorized},
		{"LAN client with header", true, "192.168.1.50:41234", "/api/hassio_ingress/abc", http.StatusUnauthorized},
		{"other add-on with header", true, "172.30.33.4:41234", "/api/hassio_ingress/abc", http.StatusUnauthorized},
		{"not an add-on", false, "172.30.32.2:41234", "/api/hassio_ingress/abc", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			auth := NewAuthMiddleware(true, "admin", "secret", "")
			if tt.trust {
				auth.TrustHAIngress()
			}
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = tt.remote
			if tt.header != "" {
				req.Header.Set("X-Ingress-Path", tt.header)
			}
			w := httptest.NewRecorder()
			auth.Wrap(ok)(w, req)
			if w.Code != tt.want {
				t.Errorf("got %d, want %d", w.Code, tt.want)
			}
		})
	}
}

func TestAuthMiddleware_APIUnauthorizedIsJSON(t *testing.T) {
	auth := NewAuthMiddleware(true, "admin", "secret", "")
	handler := auth.Wrap(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest("GET", "/api/cameras", nil))
	if w.Code != http.StatusUnauthorized || w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("/api/: %d %q, want 401 application/json", w.Code, w.Header().Get("Content-Type"))
	}
	if w.Header().Get("WWW-Authenticate") == "" {
		t.Error("/api/: no WWW-Authenticate header")
	}

	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest("GET", "/camera/front", nil))
	if w.Code != http.StatusUnauthorized || w.Header().Get("Content-Type") == "application/json" {
		t.Errorf("page: %d %q, want 401 text", w.Code, w.Header().Get("Content-Type"))
	}
}
