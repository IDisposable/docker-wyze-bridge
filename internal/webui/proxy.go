package webui

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// hlsMediaFiles are the go2rtc HLS session files the proxy forwards.
// go2rtc serves them at /api/hls/<file>?id=<session>.
var hlsMediaFiles = map[string]bool{
	"playlist.m3u8": true,
	"segment.ts":    true,
	"init.mp4":      true,
	"segment.m4s":   true,
}

// hlsMasterQueryKeys are the browser query keys passed on to go2rtc's
// /api/stream.m3u8: its format choices. Everything else is dropped.
var hlsMasterQueryKeys = []string{"mp4", "video", "audio"}

// handleHLSProxy proxies HLS requests from the browser through our bridge
// to go2rtc. This lets the browser make same-origin requests to the
// bridge (http://HOST:5080/hls/...) which avoids CORS entirely, and
// means the response goes through our CORS middleware on the way out.
//
// Only GET and HEAD are accepted, and only these paths (anything else
// is a 404 before go2rtc is contacted, so go2rtc's own API — config,
// restart, exit, streams — is never reachable through this route):
//
//	/hls/{cam}.m3u8            → /api/stream.m3u8?src={cam}  (master; only mp4/video/audio passed on)
//	/hls/hls/playlist.m3u8?id  → /api/hls/playlist.m3u8?id   (media)
//	/hls/hls/segment.ts?id     → /api/hls/segment.ts?id      (TS)
//	/hls/hls/init.mp4?id       → /api/hls/init.mp4?id        (fMP4)
//	/hls/hls/segment.m4s?id    → /api/hls/segment.m4s?id
//	/hls/playlist.m3u8?id etc. → same /api/hls/<file>, query kept
//
// The master playlist returned by go2rtc references the media playlist
// as the relative URL "hls/playlist.m3u8?id=...". Clients resolve that
// against /hls/{cam}.m3u8, so it comes back as /hls/hls/playlist.m3u8.
// video-rtc.js's native-HLS fallback instead rewrites "hls/" to
// "/hls/", so it asks for /hls/playlist.m3u8; both forms are accepted.
//
// {cam} must be a known camera. A camera named "playlist" collides
// with the media playlist: /hls/playlist.m3u8 is the media file when
// the request carries a session id (id=...), the camera otherwise.
func (s *Server) handleHLSProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/hls/")
	if path == "" {
		http.Error(w, "camera name required", http.StatusBadRequest)
		return
	}

	var upstreamPath, upstreamQuery string
	media := strings.TrimPrefix(path, "hls/")
	q := r.URL.Query()
	switch {
	case strings.HasSuffix(path, ".m3u8") && !strings.Contains(path, "/") &&
		!(hlsMediaFiles[path] && q.Get("id") != "") &&
		s.streamCamera(strings.TrimSuffix(path, ".m3u8")) != "":
		// Entry point: /hls/{cam}.m3u8 → /api/stream.m3u8?src={cam}
		pass := url.Values{"src": {strings.TrimSuffix(path, ".m3u8")}}
		for _, k := range hlsMasterQueryKeys {
			if vs, ok := q[k]; ok {
				pass[k] = vs
			}
		}
		upstreamPath, upstreamQuery = "/api/stream.m3u8", pass.Encode()
	case hlsMediaFiles[media] && (path == media || path == "hls/"+media):
		// Session files: the id lives in the query, passed on as is.
		upstreamPath, upstreamQuery = "/api/hls/"+media, r.URL.RawQuery
	default:
		http.NotFound(w, r)
		return
	}

	go2rtc := s.go2rtc()
	if go2rtc == nil {
		http.Error(w, "bridge still starting; go2rtc not yet ready", http.StatusServiceUnavailable)
		return
	}
	target := go2rtc.BaseURL() + upstreamPath
	if upstreamQuery != "" {
		target += "?" + upstreamQuery
	}
	s.proxyGet(w, r, go2rtc, target)
}

// setUpstreamAuth makes sure the browser's own Authorization header
// (the bridge's sign-in, or anything a page chose to send) never
// reaches go2rtc: it is replaced by go2rtc's API creds when
// GO2RTC_API_USERNAME/PASSWORD are set, and removed when not. The
// browser sees a same-origin URL under the bridge, so the creds are
// minted here rather than surfaced to the client.
func setUpstreamAuth(h http.Header, go2rtc *go2rtcmgr.APIClient) {
	h.Del("Authorization")
	if go2rtc == nil {
		return
	}
	if user, pass := go2rtc.BasicAuthCreds(); user != "" && pass != "" {
		r := http.Request{Header: h}
		r.SetBasicAuth(user, pass)
	}
}

// proxyGet forwards a GET request to an upstream URL and streams the
// response body to the client, preserving Content-Type and related
// media headers. Used for HLS playlists and segments.
func (s *Server) proxyGet(w http.ResponseWriter, r *http.Request, go2rtc *go2rtcmgr.APIClient, upstream string) {
	u, err := url.Parse(upstream)
	if err != nil {
		http.Error(w, "bad upstream url", http.StatusInternalServerError)
		return
	}

	// Use httputil.ReverseProxy for proper streaming + header handling.
	// Rewrite rather than Director: headers the browser names in its
	// Connection header are dropped before Rewrite runs, not after, so
	// "Connection: Authorization" can't strip the creds set here.
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			req := pr.Out
			req.URL.Scheme = u.Scheme
			req.URL.Host = u.Host
			req.URL.Path = u.Path
			req.URL.RawPath = ""
			req.URL.RawQuery = u.RawQuery
			req.Host = u.Host
			// Strip Origin so go2rtc sees a same-origin request and
			// doesn't need to worry about CORS headers of its own.
			req.Header.Del("Origin")
			req.Header.Del("Referer")
			req.Header["X-Forwarded-For"] = pr.In.Header["X-Forwarded-For"]
			pr.SetXForwarded()
			setUpstreamAuth(req.Header, go2rtc)
		},
		ModifyResponse: func(resp *http.Response) error {
			// A 401 here is go2rtc refusing the bridge's own request.
			// Passed on, its WWW-Authenticate makes the browser prompt
			// for a go2rtc password that this proxy then drops.
			if resp.StatusCode == http.StatusUnauthorized {
				return errors.New("go2rtc refused the bridge's API credentials (401)")
			}
			// Our own CORS middleware will set Access-Control-* on the way
			// out. Strip any upstream CORS headers to avoid duplication.
			resp.Header.Del("Access-Control-Allow-Origin")
			resp.Header.Del("Access-Control-Allow-Methods")
			resp.Header.Del("Access-Control-Allow-Headers")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			s.log.Warn().Err(err).Str("upstream", upstream).Msg("HLS proxy error")
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
		},
	}

	proxy.ServeHTTP(w, r)
}

// streamCamera returns the camera that stream src belongs to: src, or for
// its substream or the stream of a lens the camera without the suffix. ""
// when it is no camera's stream.
func (s *Server) streamCamera(src string) string {
	if s.camMgr.GetCamera(src) != nil {
		return src
	}
	if base, ok := strings.CutSuffix(src, go2rtcmgr.SubstreamSuffix); ok && s.camMgr.HasSubstream(base) {
		return base
	}
	if cam, _, ok := s.camMgr.LensStream(src); ok {
		return cam.Name()
	}
	return ""
}

// wsUpgradeTimeout bounds how long go2rtc gets to answer the upgrade.
const wsUpgradeTimeout = 10 * time.Second

// handleWSProxy proxies WebSocket upgrade requests from the browser to
// go2rtc. video-rtc.js negotiates WebRTC over a WebSocket at
// /api/ws?src=... — we expose it at /ws?src=... so the page at
// :5080 can open a same-origin WebSocket (avoids CORS + mixed-origin).
//
// Path: /ws?src={cam} → ws://127.0.0.1:1984/api/ws?src={cam}
//
// The upstream request carries only the checked camera name, never the
// browser's raw query. Bytes are relayed only after go2rtc answers
// 101 Switching Protocols; any other answer gets the browser a 502 and
// closes both sides, so a refused upgrade never leaves the browser
// holding a raw connection to go2rtc's API.
func (s *Server) handleWSProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	src := r.URL.Query().Get("src")
	if src == "" {
		http.Error(w, "src query required", http.StatusBadRequest)
		return
	}
	camName := s.streamCamera(src)
	if camName == "" {
		http.NotFound(w, r)
		return
	}

	go2rtc := s.go2rtc()
	if go2rtc == nil {
		http.Error(w, "bridge still starting; go2rtc not yet ready", http.StatusServiceUnavailable)
		return
	}
	// This relay writes plain HTTP to go2rtc. With an https://
	// GO2RTC_URL that never worked, and it would now put go2rtc's API
	// creds on the wire unencrypted, so refuse before dialing.
	base, err := url.Parse(go2rtc.BaseURL())
	if err != nil || base.Scheme != "http" || base.Host == "" {
		s.log.Warn().Str("cam", src).Msg("WS proxy: live view through the bridge needs an http:// GO2RTC_URL")
		http.Error(w, "websocket relay needs an http:// go2rtc URL", http.StatusBadGateway)
		return
	}
	upstreamHost := base.Host
	if base.Port() == "" {
		upstreamHost = net.JoinHostPort(base.Hostname(), "80")
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
		return
	}

	// Dial go2rtc
	upstream, err := net.DialTimeout("tcp", upstreamHost, 5*time.Second)
	if err != nil {
		s.log.Warn().Err(err).Str("cam", src).Msg("WS proxy upstream dial failed")
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
		return
	}

	// Build the upstream request from the checked camera name. The
	// browser's WebSocket headers (Upgrade, Connection, Sec-WebSocket-*)
	// go along; its query, body, Origin and Authorization don't.
	req := r.Clone(r.Context())
	req.URL = &url.URL{Path: "/api/ws", RawQuery: url.Values{"src": {src}}.Encode()}
	req.Host = upstreamHost
	req.RequestURI = ""
	req.Body = nil
	req.ContentLength = 0
	req.TransferEncoding = nil
	req.Close = false
	req.Header.Del("Origin")
	setUpstreamAuth(req.Header, go2rtc)

	_ = upstream.SetDeadline(time.Now().Add(wsUpgradeTimeout))
	if err := req.Write(upstream); err != nil {
		upstream.Close()
		s.log.Warn().Err(err).Str("cam", src).Msg("WS proxy upstream write failed")
		w.Header().Set("Connection", "close")
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
		return
	}
	// upBuf may hold bytes go2rtc sent right after its response headers;
	// it stays the reader for the upstream side from here on.
	upBuf := bufio.NewReader(upstream)
	resp, err := http.ReadResponse(upBuf, req)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		upstream.Close()
		ev := s.log.Warn().Str("cam", src)
		if err != nil {
			ev = ev.Err(err)
		} else {
			ev = ev.Int("status", resp.StatusCode)
		}
		ev.Msg("WS proxy: go2rtc refused the upgrade")
		w.Header().Set("Connection", "close")
		http.Error(w, "upstream refused websocket upgrade", http.StatusBadGateway)
		return
	}
	_ = upstream.SetDeadline(time.Time{})

	// Hijack the client connection so we can shuttle raw bytes.
	// clientBuf may hold bytes the browser sent after its request.
	client, clientBuf, err := hijacker.Hijack()
	if err != nil {
		upstream.Close()
		s.log.Warn().Err(err).Msg("WS proxy hijack failed")
		return
	}

	// Relay go2rtc's 101 to the browser as go2rtc sent it.
	var head bytes.Buffer
	fmt.Fprintf(&head, "HTTP/1.1 %s\r\n", resp.Status)
	_ = resp.Header.Write(&head)
	head.WriteString("\r\n")
	if _, err := client.Write(head.Bytes()); err != nil {
		upstream.Close()
		client.Close()
		return
	}

	s.log.Debug().Str("cam", src).Msg("WS proxy established")

	// The browser is pulling this stream for as long as the socket is
	// up: that's what makes "no video" (rather than "idle") the right
	// status when go2rtc can't deliver. And go2rtc's answer to a dial
	// that failed goes to the player as a text frame, not to its log,
	// so it's read off the bytes on the way through (see wssniff.go).
	// A substream viewer pulls the camera too. Its errors can be the
	// transcode's, not the camera's, so they are not recorded.
	cam := s.camMgr.GetCamera(camName)
	if cam != nil {
		cam.AddPuller(1)
		defer cam.AddPuller(-1)
	}
	s.sockets.add(camName, upstream)
	defer s.sockets.remove(camName, upstream)
	sniff := newWSSniffer(func(text string) {
		if msg := go2rtcWSError(text); msg != "" && src == camName {
			s.camMgr.RecordStreamError(s.rootCtx, src, msg)
		}
	})

	// Bidirectional copy until either side closes
	done := make(chan struct{}, 2)
	safe.Go("ws proxy up", func() {
		defer func() { done <- struct{}{} }()
		_, _ = io.Copy(upstream, clientBuf.Reader)
	})
	safe.Go("ws proxy down", func() {
		defer func() { done <- struct{}{} }()
		_, _ = io.Copy(client, io.TeeReader(upBuf, sniff))
	})
	<-done
	upstream.Close()
	client.Close()
}

// wsSockets tracks the go2rtc side of every open /ws proxy connection,
// per camera, so a camera's players can be sent off to reconnect.
type wsSockets struct {
	mu    sync.Mutex
	conns map[string]map[net.Conn]struct{}
}

func (w *wsSockets) add(cam string, c net.Conn) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.conns == nil {
		w.conns = make(map[string]map[net.Conn]struct{})
	}
	if w.conns[cam] == nil {
		w.conns[cam] = make(map[net.Conn]struct{})
	}
	w.conns[cam][c] = struct{}{}
}

func (w *wsSockets) remove(cam string, c net.Conn) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.conns[cam], c)
	if len(w.conns[cam]) == 0 {
		delete(w.conns, cam)
	}
}

// DropStreamSockets closes every player socket open on a camera and
// returns how many there were. Called after the bridge replaced the
// camera's go2rtc stream: players still attached to the old one would
// wait on it forever, and a closed socket makes them connect again
// (video-rtc.js on its own, video-stream.js for a WebRTC player).
func (s *Server) DropStreamSockets(cam string) int {
	s.sockets.mu.Lock()
	conns := make([]net.Conn, 0, len(s.sockets.conns[cam]))
	for c := range s.sockets.conns[cam] {
		conns = append(conns, c)
	}
	s.sockets.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	return len(conns)
}
