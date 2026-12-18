package webui

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// fakeGo2RTC records every request that reaches it, so a test can say
// "go2rtc never heard about this" rather than only checking the status
// the bridge returned.
type fakeGo2RTC struct {
	srv *httptest.Server

	mu        sync.Mutex
	reqs      []fakeReq
	wsMode    int // 0 = accept the upgrade; otherwise the status to refuse with
	hlsStatus int // 0 = serve HLS; otherwise the status to refuse HLS with
}

type fakeReq struct {
	Method string
	URI    string
	Auth   []string
}

func newFakeGo2RTC(t *testing.T) *fakeGo2RTC {
	t.Helper()
	f := &fakeGo2RTC{}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGo2RTC) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.reqs = append(f.reqs, fakeReq{r.Method, r.RequestURI, r.Header.Values("Authorization")})
	wsMode, hlsStatus := f.wsMode, f.hlsStatus
	f.mu.Unlock()

	switch {
	case hlsStatus != 0 && (r.URL.Path == "/api/stream.m3u8" || strings.HasPrefix(r.URL.Path, "/api/hls/")):
		// What go2rtc's own sign-in check answers.
		w.Header().Set("Www-Authenticate", `Basic realm="go2rtc"`)
		http.Error(w, "Unauthorized", hlsStatus)
	case r.URL.Path == "/api/stream.m3u8":
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		io.WriteString(w, "#EXTM3U\nhls/playlist.m3u8?id=abc\n")
	case strings.HasPrefix(r.URL.Path, "/api/hls/"):
		io.WriteString(w, "media")
	case r.URL.Path == "/api/frame.jpeg":
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0})
	case r.URL.Path == "/api/ws":
		if wsMode != 0 {
			http.Error(w, "refused", wsMode)
			return
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		// The first bytes after the headers go out in the same write,
		// so the bridge has them buffered when it parses the 101.
		io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: test\r\n\r\nhello-from-go2rtc")
		buf := make([]byte, 1024)
		for {
			n, err := rw.Read(buf)
			if n > 0 {
				conn.Write(append([]byte("echo:"), buf[:n]...))
			}
			if err != nil {
				return
			}
		}
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGo2RTC) requests() []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeReq(nil), f.reqs...)
}

func (f *fakeGo2RTC) reset() {
	f.mu.Lock()
	f.reqs = nil
	f.mu.Unlock()
}

// proxyTestServer is a bridge Server with cameras "front" and
// "playlist", pointed at a recording fake go2rtc.
func proxyTestServer(t *testing.T) (*Server, *fakeGo2RTC) {
	t.Helper()
	srv, _ := testServer(t)
	fake := newFakeGo2RTC(t)
	srv.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(fake.srv.URL, zerolog.Nop()))
	for _, name := range []string{"front", "playlist"} {
		srv.camMgr.InjectCamera(name, camera.NewCamera(wyzeapi.CameraInfo{Name: name}, "hd", true, false))
	}
	return srv, fake
}

func serveVia(h http.Handler, method, target string, hdr http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// TestProxyRoutes_RefusedNeverReachGo2RTC: go2rtc's own API (config,
// restart, exit, streams, frame) and encoded traversal attempts are
// refused by the bridge before go2rtc is contacted.
func TestProxyRoutes_RefusedNeverReachGo2RTC(t *testing.T) {
	srv, fake := proxyTestServer(t)
	h := srv.handler()

	cases := []struct{ method, target string }{
		{"GET", "/hls/config"},
		{"POST", "/hls/config"},
		{"POST", "/hls/restart"},
		{"GET", "/hls/restart"},
		{"POST", "/hls/exit"},
		{"GET", "/hls/exit"},
		{"GET", "/hls/streams"},
		{"PUT", "/hls/streams?name=x&src=exec:id"},
		{"DELETE", "/hls/streams?src=front"},
		{"GET", "/hls/frame.jpeg?src=x"},
		{"GET", "/hls/%2e%2e/config"},
		{"GET", "/hls/hls%2F..%2Fconfig"},
		{"GET", "/hls/hls/config"},
		{"GET", "/hls/hls/hls/playlist.m3u8?id=abc"},
		{"GET", "/hls/stream.m3u8?src=rtsp://example"},
		{"GET", "/hls/nosuch.m3u8"},
		{"GET", "/api/snapshot/rtsp:%2F%2Fexample"},
		{"GET", "/api/snapshot/unknown"},
		{"GET", "/api/snapshot/exec:id"},
	}
	for _, c := range cases {
		w := serveVia(h, c.method, c.target, nil)
		if w.Code >= 200 && w.Code < 300 {
			t.Errorf("%s %s = %d, want a refusal", c.method, c.target, w.Code)
		}
		if got := fake.requests(); len(got) != 0 {
			t.Errorf("%s %s reached go2rtc: %+v", c.method, c.target, got)
		}
		fake.reset()
	}
}

// TestProxyRoutes_StatusCodes pins the refusal codes: unknown camera
// 404, a non-GET/HEAD method on an allowed path 405, and OPTIONS still
// answered 204 by the CORS layer.
func TestProxyRoutes_StatusCodes(t *testing.T) {
	srv, fake := proxyTestServer(t)
	h := srv.handler()

	cases := []struct {
		method, target string
		want           int
	}{
		{"GET", "/hls/nosuch.m3u8", http.StatusNotFound},
		{"GET", "/hls/config", http.StatusNotFound},
		{"GET", "/api/snapshot/unknown", http.StatusNotFound},
		{"POST", "/hls/front.m3u8", http.StatusMethodNotAllowed},
		{"PUT", "/hls/hls/segment.ts?id=abc", http.StatusMethodNotAllowed},
		{"DELETE", "/hls/playlist.m3u8?id=abc", http.StatusMethodNotAllowed},
		{"POST", "/ws?src=front", http.StatusMethodNotAllowed},
		{"PUT", "/ws?src=front", http.StatusMethodNotAllowed},
		{"OPTIONS", "/hls/front.m3u8", http.StatusNoContent},
		{"OPTIONS", "/hls/config", http.StatusNoContent},
	}
	for _, c := range cases {
		if w := serveVia(h, c.method, c.target, nil); w.Code != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.target, w.Code, c.want)
		}
	}
	if got := fake.requests(); len(got) != 0 {
		t.Errorf("refused requests reached go2rtc: %+v", got)
	}
}

// TestProxyRoutes_AllowedReachGo2RTC: the paths the players use get
// through, to the right go2rtc path, with only the allowed query.
func TestProxyRoutes_AllowedReachGo2RTC(t *testing.T) {
	srv, fake := proxyTestServer(t)
	h := srv.handler()

	cases := []struct {
		method, target string
		wantURI        string
	}{
		// Master playlist: src comes from the path; only mp4/video/audio pass.
		{"GET", "/hls/front.m3u8", "/api/stream.m3u8?src=front"},
		{"GET", "/hls/front.m3u8?mp4=flac&video=all&audio=all&src=evil&x=1",
			"/api/stream.m3u8?audio=all&mp4=flac&src=front&video=all"},
		{"HEAD", "/hls/front.m3u8", "/api/stream.m3u8?src=front"},
		// Session files under /hls/hls/ (relative to the master playlist).
		{"GET", "/hls/hls/playlist.m3u8?id=abc", "/api/hls/playlist.m3u8?id=abc"},
		{"GET", "/hls/hls/segment.ts?id=abc&n=3", "/api/hls/segment.ts?id=abc&n=3"},
		{"HEAD", "/hls/hls/init.mp4?id=abc", "/api/hls/init.mp4?id=abc"},
		{"GET", "/hls/hls/segment.m4s?id=abc&n=4", "/api/hls/segment.m4s?id=abc&n=4"},
		// The same files directly under /hls/ (video-rtc.js's native-HLS fallback).
		{"GET", "/hls/playlist.m3u8?id=abc", "/api/hls/playlist.m3u8?id=abc"},
		{"GET", "/hls/segment.ts?id=abc", "/api/hls/segment.ts?id=abc"},
		{"GET", "/hls/init.mp4?id=abc", "/api/hls/init.mp4?id=abc"},
		{"GET", "/hls/segment.m4s?id=abc", "/api/hls/segment.m4s?id=abc"},
		// A camera named "playlist": the camera without id=, the media file with it.
		{"GET", "/hls/playlist.m3u8", "/api/stream.m3u8?src=playlist"},
		{"GET", "/hls/playlist.m3u8?id=", "/api/stream.m3u8?src=playlist"},
		// Snapshot of a known camera.
		{"GET", "/api/snapshot/front", "/api/frame.jpeg?src=front"},
	}
	for _, c := range cases {
		fake.reset()
		w := serveVia(h, c.method, c.target, nil)
		if w.Code != http.StatusOK {
			t.Errorf("%s %s = %d, want 200", c.method, c.target, w.Code)
		}
		got := fake.requests()
		if len(got) != 1 || got[0].URI != c.wantURI || got[0].Method != c.method {
			t.Errorf("%s %s reached go2rtc as %+v, want one %s %s", c.method, c.target, got, c.method, c.wantURI)
		}
	}
}

// TestProxyRoutes_BrowserAuthorizationDropped: the browser's own
// Authorization header (the bridge's sign-in, or two of them) never
// reaches go2rtc through the HLS proxy.
func TestProxyRoutes_BrowserAuthorizationDropped(t *testing.T) {
	srv, fake := proxyTestServer(t)
	h := srv.handler()
	hdr := http.Header{"Authorization": {"Basic YnJvd3NlcjpzZWNyZXQ=", "Bearer second"}}
	for _, target := range []string{"/hls/front.m3u8", "/hls/hls/segment.ts?id=abc"} {
		fake.reset()
		if w := serveVia(h, "GET", target, hdr); w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", target, w.Code)
		}
		got := fake.requests()
		if len(got) != 1 || len(got[0].Auth) != 0 {
			t.Errorf("GET %s: go2rtc saw Authorization %+v, want none", target, got)
		}
	}
}

// wsRequest is a browser's upgrade request with extra query params and
// two Authorization headers of its own.
const wsRequest = "GET /ws?src=front&src=other&mode=evil&id=x HTTP/1.1\r\n" +
	"Host: bridge\r\n" +
	"Upgrade: websocket\r\n" +
	"Connection: Upgrade\r\n" +
	"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
	"Sec-WebSocket-Version: 13\r\n" +
	"Authorization: Basic YnJvd3NlcjpzZWNyZXQ=\r\n" +
	"Authorization: Bearer second\r\n" +
	"\r\n"

func dialBridge(t *testing.T, srv *Server) net.Conn {
	t.Helper()
	bridge := httptest.NewServer(srv.handler())
	t.Cleanup(bridge.Close)
	conn, err := net.Dial("tcp", strings.TrimPrefix(bridge.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	return conn
}

// TestWSProxy_RefusedUpgradeClosesBothSides: when go2rtc refuses the
// upgrade the browser gets an error and its connection closes, and a
// second request sent down the same connection never reaches go2rtc.
func TestWSProxy_RefusedUpgradeClosesBothSides(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusBadRequest} {
		srv, fake := proxyTestServer(t)
		fake.wsMode = status
		conn := dialBridge(t, srv)

		second := "PUT /api/streams?name=x&src=exec:id HTTP/1.1\r\nHost: go2rtc\r\n\r\n" +
			"POST /api/restart HTTP/1.1\r\nHost: go2rtc\r\nContent-Length: 0\r\n\r\n"
		if _, err := io.WriteString(conn, wsRequest+second); err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("go2rtc %d: reading bridge answer: %v", status, err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Errorf("go2rtc %d: browser got %d, want an error", status, resp.StatusCode)
		}
		// The bridge closes the connection: no further answers come.
		if rest, err := io.ReadAll(br); err != nil || len(rest) != 0 {
			t.Errorf("go2rtc %d: after the error the connection gave %q, %v; want a clean close", status, rest, err)
		}

		// Give anything that might still be relayed a moment to land.
		time.Sleep(100 * time.Millisecond)
		got := fake.requests()
		if len(got) != 1 {
			t.Fatalf("go2rtc %d: go2rtc saw %d requests %+v, want only the upgrade attempt", status, len(got), got)
		}
		if got[0].URI != "/api/ws?src=front" {
			t.Errorf("go2rtc %d: upgrade went to %q, want /api/ws?src=front", status, got[0].URI)
		}
		if len(got[0].Auth) != 0 {
			t.Errorf("go2rtc %d: go2rtc saw Authorization %q, want none", status, got[0].Auth)
		}
	}
}

// TestWSProxy_UpgradeRelaysBothWays: an accepted upgrade relays go2rtc's
// 101 and then bytes both ways, including bytes either side sent in
// the same packet as its headers.
func TestWSProxy_UpgradeRelaysBothWays(t *testing.T) {
	srv, fake := proxyTestServer(t)
	conn := dialBridge(t, srv)

	if _, err := io.WriteString(conn, wsRequest+"early"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("reading 101: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != "test" {
		t.Fatalf("browser got %d %v, want go2rtc's 101", resp.StatusCode, resp.Header)
	}
	readExactly := func(want string) {
		t.Helper()
		buf := make([]byte, len(want))
		if _, err := io.ReadFull(br, buf); err != nil || string(buf) != want {
			t.Fatalf("read %q (%v), want %q", buf, err, want)
		}
	}
	readExactly("hello-from-go2rtc")
	readExactly("echo:early")
	io.WriteString(conn, "ping")
	readExactly("echo:ping")

	got := fake.requests()
	if len(got) != 1 || got[0].URI != "/api/ws?src=front" || len(got[0].Auth) != 0 {
		t.Errorf("go2rtc saw %+v, want one /api/ws?src=front with no Authorization", got)
	}
}

// TestProxyRoutes_Upstream401NotPassedOn: if go2rtc refuses the
// bridge's own request, the browser gets a 502 and no sign-in prompt.
// A passed-on 401 would make the browser ask for a "go2rtc" password
// the proxy then drops, in a loop.
func TestProxyRoutes_Upstream401NotPassedOn(t *testing.T) {
	srv, fake := proxyTestServer(t)
	fake.hlsStatus = http.StatusUnauthorized
	h := srv.handler()
	for _, target := range []string{"/hls/front.m3u8", "/hls/hls/segment.ts?id=abc"} {
		w := serveVia(h, "GET", target, nil)
		if w.Code != http.StatusBadGateway {
			t.Errorf("GET %s = %d, want 502", target, w.Code)
		}
		if got := w.Header().Get("Www-Authenticate"); got != "" {
			t.Errorf("GET %s passed on Www-Authenticate %q", target, got)
		}
	}
}

// TestWSProxy_HTTPSUpstreamRefused: the WS relay speaks plain HTTP to
// go2rtc. With an https:// GO2RTC_URL it must refuse rather than send
// the request (and go2rtc's API creds) unencrypted to the TLS port.
func TestWSProxy_HTTPSUpstreamRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	dialled := make(chan struct{}, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		c.Close()
		dialled <- struct{}{}
	}()

	srv, _ := proxyTestServer(t)
	srv.SetGo2RTCAPI(go2rtcmgr.NewAPIClient("https://"+ln.Addr().String(), zerolog.Nop()))
	conn := dialBridge(t, srv)
	if _, err := io.WriteString(conn, wsRequest); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("reading bridge answer: %v", err)
	}
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("browser got %d, want 502", resp.StatusCode)
	}
	select {
	case <-dialled:
		t.Error("the bridge opened a plain connection to the https upstream")
	case <-time.After(200 * time.Millisecond):
	}
}
