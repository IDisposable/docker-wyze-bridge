package camera

import (
	"context"

	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Generate a private test CA and single-purpose leaves for this test only.
func mapTestPKI(t *testing.T, cfg mapConfig) (tls.Certificate, *x509.CertPool, func(string)) {
	t.Helper()
	now := time.Now()
	var signer ed25519.PrivateKey
	var root *x509.Certificate
	serial := int64(0)
	issue := func(dns string, usage x509.ExtKeyUsage) ([]byte, []byte) {
		serial++
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		c := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
		if root == nil {
			c.IsCA = true
			c.BasicConstraintsValid = true
			c.KeyUsage = x509.KeyUsageCertSign
			root, signer = c, key
		} else {
			c.DNSNames = []string{dns}
			c.ExtKeyUsage = []x509.ExtKeyUsage{usage}
		}
		cert, err := x509.CreateCertificate(rand.Reader, c, root, pub, signer)
		if err != nil {
			t.Fatal(err)
		}
		private, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})
	}
	writeFile := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(cfg.dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ca, _ := issue("", 0)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("test CA")
	}
	writeFile("ca.crt", ca)
	server, err := tls.X509KeyPair(issue(cfg.serverDNS, x509.ExtKeyUsageServerAuth))
	if err != nil {
		t.Fatal(err)
	}
	return server, pool, func(dns string) {
		cert, key := issue(dns, x509.ExtKeyUsageClientAuth)
		writeFile("tls.crt", cert)
		writeFile("tls.key", key)
	}
}

func TestCameraMapMTLS(t *testing.T) {
	cfg := mapConfig{dir: t.TempDir(), ClientDNS: "sender.example", serverDNS: "collector.example"}
	cert, pool, rotate := mapTestPKI(t, cfg)
	rotate("other.example")
	if cfg.loadMapTLS() != nil {
		t.Fatal("wrong client accepted")
	}
	rotate(cfg.ClientDNS)
	const expected = `[{"name":"one","mac":null}]`
	received := make(chan string, 5)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != "POST" || r.RequestURI != "/v1/camera-map" || r.Proto != "HTTP/1.1" || r.TLS.Version != tls.VersionTLS13 || len(r.TLS.VerifiedChains) == 0 ||
			r.ContentLength != int64(len(expected)) || len(r.TransferEncoding) != 0 || string(body) != expected ||
			r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Observed-At") != "1700000000" || r.Header.Get("X-Discovery-Generation") != "7" || len(r.Header) != 4 {
			t.Error("unexpected request")
		}
		received <- r.RemoteAddr
		if len(received) == 4 {
			http.Redirect(w, r, "/unexpected", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13}
	srv.StartTLS()
	defer srv.Close()
	// Dial only the local listener. Verify the configured DNS SAN.
	cfg.URL = srv.URL + "/v1/camera-map"
	snap := &mapSnapshot{observed: time.Unix(1700000000, 0), generation: 7, rows: []mapRow{{Name: "one"}}, valid: t.Context()}
	var sender mapSender
	defer sender.close()
	post := func() bool { return sender.post(t.Context(), cfg, snap, time.Now().Add(time.Minute), cfg.loadMapTLS()) }
	if !post() || !post() {
		t.Fatal("delivery failed")
	}
	rotate(cfg.ClientDNS)
	if !post() || post() || len(received) != 4 {
		t.Fatal("rotation or redirect handling failed")
	}
	first, repeat, rotated := <-received, <-received, <-received
	if first != repeat || rotated == repeat {
		t.Fatal("connection reuse or rotation failed")
	}
	sender.close()
	cfg.serverDNS = "wrong.example"
	if post() {
		t.Fatal("wrong server accepted")
	}
}

func TestCameraMapSlowReceiver(t *testing.T) {
	m, _ := discoveringManager(t)
	cfg := mapConfig{dir: t.TempDir(), ClientDNS: "sender.example", serverDNS: "collector.example", Cameras: []mapBinding{{"one", "Backyard"}}}
	cert, pool, rotate := mapTestPKI(t, cfg)
	rotate(cfg.ClientDNS)
	blocked, closed := make(chan struct{}, 1), make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(t.Context())
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case blocked <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-r.Context().Done():
			closed <- struct{}{}
		case <-ctx.Done():
		}
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
	srv.StartTLS()
	defer srv.Close()
	defer cancel()
	cfg.URL = srv.URL + "/v1/camera-map"
	o := &mapExporter{config: cfg, changed: make(chan struct{}, 1)}
	m.cameraMap = o
	go m.RunCameraMap(ctx)
	if err := m.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not send initial map")
	}
	done := make(chan error, 1)
	go func() { done <- m.Discover(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("receiver blocked discovery")
	}
	o.finish(o.begin(), nil)
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("failed discovery left the connection open")
	}
}
