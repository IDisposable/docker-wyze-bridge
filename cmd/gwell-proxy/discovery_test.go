package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
)

// newDiscoveryTest gives an empty token cache, a shim that mints tokens,
// and a discovery that returns err or a server. The int is the number of
// discoveries.
func newDiscoveryTest(t *testing.T, err error) (*wyzeShimClient, *int) {
	t.Helper()
	t.Setenv("STATE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"accessId":"1","accessToken":"%s"}`, strings.Repeat("0", 128))
	}))
	t.Cleanup(srv.Close)

	n := 0
	old := discoverDevices
	discoverDevices = func(*gwell.AccessToken) (*gwell.DiscoveryResult, error) {
		n++
		if err != nil {
			return nil, err
		}
		return &gwell.DiscoveryResult{ServerAddr: "192.0.2.1:1"}, nil
	}
	reset := func() {
		handshakes.started(time.Time{})
		handshakes.closed(time.Time{})
		sharedMu.Lock()
		sharedToken, sharedServer, sharedDevices = nil, "", nil
		sharedMu.Unlock()
	}
	reset()
	t.Cleanup(func() {
		discoverDevices = old
		reset()
	})
	return newWyzeShimClient(srv.URL, ""), &n
}

// The server refuses a video session that starts too soon after
// discovery, also when discovery failed.
func TestDiscoveryStartsTheSpacing(t *testing.T) {
	for _, derr := range []error{nil, errors.New("no reply")} {
		client, n := newDiscoveryTest(t, derr)
		if err := refreshDiscovery(client, "cam", nil); (err != nil) != (derr != nil) {
			t.Fatalf("err = %v, want %v", err, derr)
		}
		if *n != 1 {
			t.Fatalf("%d discoveries, want 1", *n)
		}
		if wait := time.Until(handshakes.videoReadyAt()); wait < handshakeGap-time.Second {
			t.Errorf("discovery error %v: next handshake after %s, want %s", derr, wait, handshakeGap)
		}
	}
}

// The cached address needs no handshake, so nothing waits for it.
func TestCachedServerDoesNotStartTheSpacing(t *testing.T) {
	client, n := newDiscoveryTest(t, nil)
	saveCache(&tokenCache{AccessID: "1", AccessToken: "x", ServerAddr: "192.0.2.2:2", CachedAt: time.Now().Unix()})
	if err := refreshDiscovery(client, "cam", nil); err != nil {
		t.Fatal(err)
	}
	if _, server, _ := getSharedState(); *n != 0 || server != "192.0.2.2:2" {
		t.Errorf("%d discoveries, server %q", *n, server)
	}
	if time.Until(handshakes.videoReadyAt()) > 0 {
		t.Error("the cached address started the spacing")
	}
}

// Two cameras that start together use one discovery.
func TestDiscoveryRunsOnceForTwoCameras(t *testing.T) {
	client, n := newDiscoveryTest(t, nil)
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- refreshDiscovery(client, "cam", nil) }()
	}
	for range 2 {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the second camera waits although the server is known")
		}
	}
	if *n != 1 {
		t.Errorf("%d discoveries, want 1", *n)
	}
}

// A camera that waits for the discovery of another one can stop.
func TestDiscoveryStopsBehindAnother(t *testing.T) {
	client, n := newDiscoveryTest(t, nil)
	discoverMu <- struct{}{}
	defer func() { <-discoverMu }()
	done := make(chan struct{})
	close(done)
	if err := refreshDiscovery(client, "cam", done); err == nil || *n != 0 {
		t.Errorf("err = %v with %d discoveries, want a stop", err, *n)
	}
}

func TestDiscoveryStops(t *testing.T) {
	client, n := newDiscoveryTest(t, nil)
	handshakes.started(time.Now())
	done := make(chan struct{})
	close(done)
	if err := refreshDiscovery(client, "cam", done); err == nil || *n != 0 {
		t.Errorf("err = %v with %d discoveries, want a stop", err, *n)
	}
}
