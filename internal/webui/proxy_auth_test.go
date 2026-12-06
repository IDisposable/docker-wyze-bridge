package webui

import (
	"bufio"
	"encoding/base64"
	"io"
	"net/http"
	"testing"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
)

const proxyTestPassword = ` pa:ss#wo'rd"x`

// withGo2RTCCreds points srv at the fake through a client that has
// go2rtc API creds set, and returns the header go2rtc should see.
func withGo2RTCCreds(srv *Server, fake *fakeGo2RTC) string {
	api := go2rtcmgr.NewAPIClient(fake.srv.URL, zerolog.Nop())
	api.SetBasicAuth("admin", proxyTestPassword)
	srv.SetGo2RTCAPI(api)
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("admin:"+proxyTestPassword))
}

// TestProxyAuth_HLSSendsExactlyGo2RTCCreds: with go2rtc creds set, the
// HLS proxy sends exactly those, whatever the browser sent.
func TestProxyAuth_HLSSendsExactlyGo2RTCCreds(t *testing.T) {
	srv, fake := proxyTestServer(t)
	want := withGo2RTCCreds(srv, fake)
	h := srv.handler()

	for _, hdr := range []http.Header{
		nil,
		{"Authorization": {"Basic YnJvd3NlcjpzZWNyZXQ="}},
		{"Authorization": {"Basic YnJvd3NlcjpzZWNyZXQ=", "Bearer second"}},
		// Naming Authorization as hop-by-hop must not strip go2rtc's creds.
		{"Connection": {"Authorization"}},
		{"Connection": {"keep-alive, Authorization"}, "Authorization": {"Bearer browser"}},
	} {
		for _, target := range []string{"/hls/front.m3u8", "/hls/hls/playlist.m3u8?id=abc", "/hls/segment.ts?id=abc"} {
			fake.reset()
			if w := serveVia(h, "GET", target, hdr); w.Code != http.StatusOK {
				t.Fatalf("GET %s = %d", target, w.Code)
			}
			got := fake.requests()
			if len(got) != 1 || len(got[0].Auth) != 1 || got[0].Auth[0] != want {
				t.Errorf("GET %s with browser auth %q: go2rtc saw %+v, want exactly %q", target, hdr["Authorization"], got, want)
			}
		}
	}
}

// TestProxyAuth_WSSendsExactlyGo2RTCCreds: same for the WebSocket
// upgrade, and the upgrade still relays.
func TestProxyAuth_WSSendsExactlyGo2RTCCreds(t *testing.T) {
	srv, fake := proxyTestServer(t)
	want := withGo2RTCCreds(srv, fake)
	conn := dialBridge(t, srv)

	if _, err := io.WriteString(conn, wsRequest); err != nil { // carries two browser Authorization headers
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	buf := make([]byte, len("hello-from-go2rtc"))
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "hello-from-go2rtc" {
		t.Fatalf("relay: %q %v", buf, err)
	}
	got := fake.requests()
	if len(got) != 1 || got[0].URI != "/api/ws?src=front" || len(got[0].Auth) != 1 || got[0].Auth[0] != want {
		t.Errorf("go2rtc saw %+v, want one /api/ws?src=front with exactly %q", got, want)
	}
}
