package camera

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const mapPeriod = 30 * time.Second

// No system roots, alternate identities, or dual-purpose leaves.
func mapIdentity(c *x509.Certificate, dns string, usage x509.ExtKeyUsage) bool {
	return !c.IsCA && len(c.DNSNames) == 1 && c.DNSNames[0] == dns &&
		len(c.IPAddresses)+len(c.URIs)+len(c.EmailAddresses)+len(c.UnknownExtKeyUsage) == 0 &&
		len(c.ExtKeyUsage) == 1 && c.ExtKeyUsage[0] == usage
}

type mapTLS struct {
	roots *x509.CertPool
	pair  tls.Certificate
}

func (cfg mapConfig) mapCredentials(ca, cert, key []byte) *mapTLS {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || !mapIdentity(leaf, cfg.ClientDNS, x509.ExtKeyUsageClientAuth) {
		return nil
	}
	chain := x509.NewCertPool()
	for _, der := range pair.Certificate[1:] {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			return nil
		}
		chain.AddCert(c)
	}
	_, err = leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: chain, DNSName: cfg.ClientDNS, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	if err != nil {
		return nil
	}
	pair.Leaf = leaf
	return &mapTLS{roots, pair}
}

// Reopen all three files for each send. An incomplete rotation fails
// closed for the map only. The next attempt uses the latest projection.
func (cfg mapConfig) loadMapTLS() *mapTLS {
	ca, e1 := os.ReadFile(filepath.Join(cfg.dir, "ca.crt"))
	cert, e2 := os.ReadFile(filepath.Join(cfg.dir, "tls.crt"))
	key, e3 := os.ReadFile(filepath.Join(cfg.dir, "tls.key"))
	if e1 != nil || e2 != nil || e3 != nil {
		return nil
	}
	return cfg.mapCredentials(ca, cert, key)
}

func (w *mapTLS) transport(cfg mapConfig) *http.Transport {
	// RoundTrip never follows redirects or consults proxy environment variables.
	t := &http.Transport{MaxConnsPerHost: 1, MaxIdleConns: 1, IdleConnTimeout: 55 * time.Second, DisableCompression: true, MaxResponseHeaderBytes: 4096}
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	t.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		requested := false
		d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: &tls.Config{
			MinVersion: tls.VersionTLS13, ServerName: cfg.serverDNS, RootCAs: w.roots,
			NextProtos: []string{"http/1.1"},
			GetClientCertificate: func(info *tls.CertificateRequestInfo) (*tls.Certificate, error) {
				if err := info.SupportsCertificate(&w.pair); err != nil {
					return nil, err
				}
				requested = true
				return &w.pair, nil
			},
			VerifyConnection: func(cs tls.ConnectionState) error {
				if !mapIdentity(cs.PeerCertificates[0], cfg.serverDNS, x509.ExtKeyUsageServerAuth) {
					return errors.New("camera map: invalid collector identity")
				}
				return nil
			},
		}}
		conn, err := d.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		if !requested {
			conn.Close()
			return nil, errors.New("camera map: client certificate not requested")
		}
		return conn, nil
	}
	return t
}

func (cfg mapConfig) mapRequest(ctx context.Context, snapshot *mapSnapshot) *http.Request {
	data, err := json.Marshal(snapshot.rows)
	if err != nil || len(data) > 1024 || snapshot.observed.Unix() <= 0 ||
		snapshot.generation == 0 || snapshot.generation > 9_999_999_999_999_999_999 {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, bytes.NewReader(data))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Observed-At", strconv.FormatInt(snapshot.observed.Unix(), 10))
	req.Header.Set("X-Discovery-Generation", strconv.FormatUint(snapshot.generation, 10))
	req.Header.Set("User-Agent", "")
	req.GetBody = nil // no replay on a broken reused connection
	return req
}

type mapSender struct {
	transport   *http.Transport
	credentials *mapTLS
	valid       context.Context
	expires     time.Time
}

func (s *mapSender) close() {
	if s.transport != nil {
		s.transport.CloseIdleConnections()
	}
	*s = mapSender{}
}

func (s *mapSender) post(ctx context.Context, cfg mapConfig, snapshot *mapSnapshot, expiry time.Time, w *mapTLS) bool {
	if w == nil || snapshot.valid.Err() != nil {
		return false
	}
	if s.transport == nil || s.valid != snapshot.valid || !time.Now().Before(s.expires) ||
		!s.credentials.roots.Equal(w.roots) || !s.credentials.pair.Leaf.Equal(w.pair.Leaf) {
		s.close()
		s.transport = w.transport(cfg)
		s.credentials = w
		s.valid = snapshot.valid
		s.expires = w.pair.Leaf.NotAfter
	}
	deadline := time.Now().Add(5 * time.Second)
	if expiry.Before(deadline) {
		deadline = expiry
	}
	if s.expires.Before(deadline) {
		deadline = s.expires
	}
	send, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	stop := context.AfterFunc(snapshot.valid, cancel)
	defer stop()
	req := cfg.mapRequest(send, snapshot)
	if req == nil || snapshot.valid.Err() != nil {
		return false
	}
	response, err := s.transport.RoundTrip(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent || response.Close ||
		response.TLS == nil || response.Proto != "HTTP/1.1" || response.ContentLength != 0 ||
		len(response.TransferEncoding) != 0 || response.Header.Get("Content-Encoding") != "" {
		return false
	}
	if until := response.TLS.PeerCertificates[0].NotAfter; until.Before(s.expires) {
		s.expires = until
	}
	return true
}

// One outbound owner. Never queue camera records, log the request, or
// change the discovery schedule when the collector is unavailable.
func (o *mapExporter) run(ctx context.Context, refresh time.Duration) {
	var s mapSender
	defer s.close()
	var last *mapSnapshot
	var next time.Time
	for ctx.Err() == nil {
		now := time.Now()
		snap := o.current(now, refresh)
		var wake <-chan time.Time
		if snap == nil {
			s.close()
			last = nil
		} else {
			expiry := snap.expiry(refresh)
			if snap != last || !now.Before(next) {
				// The receiver requires strictly increasing seconds per connection.
				if last != nil && snap != last && !snap.observed.After(last.observed) {
					s.close()
				}
				last, next = snap, now.Add(mapPeriod)
				w := o.config.loadMapTLS()
				if o.current(time.Now(), refresh) != snap {
					continue
				}
				if !s.post(ctx, o.config, snap, expiry, w) {
					s.close()
				}
			}
			if s.transport != nil && !time.Now().Before(s.expires) {
				s.close()
			}
			due := next
			if expiry.Before(due) {
				due = expiry
			}
			if s.transport != nil && s.expires.Before(due) {
				due = s.expires
			}
			wake = time.After(time.Until(due))
		}
		select {
		case <-ctx.Done():
			return
		case <-o.changed:
		case <-wake:
		}
	}
}

// RunCameraMap owns the single outbound connection for this manager.
func (m *Manager) RunCameraMap(ctx context.Context) {
	if m.cameraMap != nil {
		m.cameraMap.run(ctx, m.cfg.RefreshInterval)
	}
}
