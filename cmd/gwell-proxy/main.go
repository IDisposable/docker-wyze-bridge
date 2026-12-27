// Package main is the Wyze Gwell P2P proxy: the bridge-side sidecar
// that speaks Wyze's Gwell/IoTVideo protocol to the OG-family cameras
// (GW_GC1, GW_GC2) and serves their H.264 as MPEG-TS over HTTP. go2rtc
// pulls GET /stream/<cameraID>; the first reader starts the camera's
// P2P session and the session stops when the last reader has been gone
// for --linger. See DOCS/DESIGN.md 4.3.
//
// Ported from the `cmd/gwell-proxy/main.go` of wlatic/hacky-wyze-gwell
// at bilbaraski/hacky-wyze-gwell@c930a32 (see
// internal/gwell/upstream/README.md). Differences from upstream:
//   - pkg/wyze (a client for a Python wyze-api service) is replaced by
//     wyzeshim.go, which calls the bridge's loopback shim.
//   - Video goes out over HTTP as MPEG-TS (tsmux.go, frames.go), not
//     through an ffmpeg RTSP publisher.
//   - Sessions start on demand, not for every camera at start-up.
//   - /control/<cameraID>/ sets camera settings over a control session
//     of its own (control.go, DOCS/DESIGN.md 4.4).
//   - The token cache is in $STATE_DIR/gwell.
//
// Kept from upstream: P2P session setup is serialized (connectMu), with
// a stagger between handshakes, and DeviceName is the camera ID.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

const (
	tokenRefreshInterval = 1 * time.Hour
	cameraStagger        = 15 * time.Second
	reconnectDelay       = 10 * time.Second
	maxReconnectDelay    = 1 * time.Minute

	// nominalFPS is the frame rate the pacer assumes until it has
	// measured the camera's.
	nominalFPS = 15
)

var (
	errTokenFresh   = errors.New("token still fresh")
	errSessionPanic = errors.New("session panicked")
)

// proxyOpts holds the session tuning flags.
type proxyOpts struct {
	dumpDir        string
	deadmanTimeout time.Duration
	stallTimeout   time.Duration
	reconnectDelay time.Duration
}

var opts proxyOpts

// connectMu serializes P2P session setup across all cameras.
// The GWell P2P server gets confused when multiple sessions from the same
// account do InitInfoMsg simultaneously: frames leak between sessions,
// causing "bad count" decryption failures. Only one camera should be in
// the connect, certify, initInfo, subscribe, calling phase at a time.
var connectMu sync.Mutex

// controlBrk runs the settings control sessions (control.go).
var controlBrk *controlBroker

// tokenCache persists credentials across restarts.
type tokenCache struct {
	AccessID    string `json:"accessId"`
	AccessToken string `json:"accessToken"`
	ServerAddr  string `json:"serverAddr"`
	CachedAt    int64  `json:"cachedAt"`
	TTLSeconds  int64  `json:"ttlSeconds"`
}

func (tc *tokenCache) isValid() bool {
	if tc.AccessID == "" || tc.AccessToken == "" {
		return false
	}
	elapsed := time.Since(time.Unix(tc.CachedAt, 0))
	ttl := time.Duration(tc.TTLSeconds) * time.Second
	if ttl == 0 {
		ttl = 7 * 24 * time.Hour
	}
	return elapsed < ttl
}

// writeTracker sits in front of a session's sink. It records the last
// write for the deadman switch, can tee every byte to a file for
// offline ffprobe (--dump-h264 <dir>), and counts bytes for the
// session-end summary and the status stream.
type writeTracker struct {
	inner     io.Writer      // the session's NAL escaper
	dump      io.WriteCloser // nil when --dump-h264 isn't set
	lastWrite atomic.Int64   // unix nano
	bytesIn   atomic.Uint64  // raw bytes received from the P2P pipeline
	bytesOut  atomic.Uint64  // bytes the sink accepted
	stats     *camStats      // the camera's counters for the status stream
}

func (w *writeTracker) Write(p []byte) (int, error) {
	if len(p) > 0 {
		w.bytesIn.Add(uint64(len(p)))
	}
	if w.dump != nil && len(p) > 0 {
		_, _ = w.dump.Write(p)
	}

	n, err := w.inner.Write(p)
	if n > 0 {
		w.lastWrite.Store(time.Now().UnixNano())
		w.bytesOut.Add(uint64(n))
		if w.stats != nil {
			w.stats.add(n)
		}
	}
	return n, err
}

func (w *writeTracker) lastWriteTime() time.Time {
	ns := w.lastWrite.Load()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// Close releases the dump file if one was open. Safe to call repeatedly.
func (w *writeTracker) Close() error {
	if w.dump != nil {
		err := w.dump.Close()
		w.dump = nil
		return err
	}
	return nil
}

// cacheFilePath resolves to $STATE_DIR/gwell/token_cache.json when
// STATE_DIR is set (our bridge's convention), otherwise ./data/.
func cacheFilePath() string {
	if d := os.Getenv("STATE_DIR"); d != "" {
		return filepath.Join(d, "gwell", "token_cache.json")
	}
	return "data/token_cache.json"
}

// shared state protected by sharedMu
var (
	sharedMu      sync.Mutex
	sharedToken   *gwell.AccessToken
	sharedServer  string
	sharedDevices []gwell.DeviceInfo
)

func main() {
	// The bridge passes every value as a flag; there is no env fallback.
	apiURL := flag.String("shim-url", "", "URL of the bridge's wyze-shim, e.g. http://127.0.0.1:5080/internal/wyze")
	listen := flag.String("listen", "127.0.0.1:5081", "address of the HTTP server go2rtc pulls /stream/<cameraID> from")
	linger := flag.Duration("linger", 45*time.Second, "keep a camera's P2P session this long after its last reader leaves")
	readerTimeout := flag.Duration("reader-timeout", time.Minute, "end a reader that got no video for this long, so go2rtc sees the failure")
	flag.StringVar(&opts.dumpDir, "dump-h264", "", "if set, tee raw H.264 bytes per camera into <dir>/<cam>-<unix-ms>.h264 for offline analysis")
	flag.DurationVar(&opts.deadmanTimeout, "deadman-timeout", 30*time.Second, "max no-data interval before forcing reconnect")
	flag.DurationVar(&opts.stallTimeout, "stall-timeout", 0, "end a session when no media arrives for this long after streaming starts (0 = rely on -deadman-timeout only); a stalled relay never recovers, so a few seconds gives a fast reconnect")
	flag.DurationVar(&opts.reconnectDelay, "reconnect-delay", reconnectDelay, "wait between a session end and the next attempt (doubles on consecutive failed handshakes, max 1m)")
	statusFD := flag.Int("status-fd", 0, "if set, write a JSON status line with per-camera data counters to this inherited fd every 10s")
	flag.Parse()

	log.SetFlags(log.Ldate | log.Ltime | log.Lmicroseconds)
	log.Println("[main] Wyze GWell P2P proxy starting")
	if *apiURL == "" {
		log.Fatalf("[main] --shim-url is required")
	}
	if *statusFD > 0 {
		statusFile := openStatusFD(*statusFD)
		go safe.Loop(context.Background(), "status", func(context.Context) { runStatus(statusFile) })
	}
	log.Printf("[main] shim=%s listen=%s linger=%s deadman=%s stall=%s reconnect-delay=%s",
		*apiURL, *listen, *linger, opts.deadmanTimeout, opts.stallTimeout, opts.reconnectDelay)

	client := newWyzeShimClient(*apiURL)
	controlBrk = newControlBroker(openControl(client))
	p := &proxy{
		ctl:    controlBrk,
		ptz:    livePTZ,
		client: client,
		loop: func(id string, newSink func() io.Writer, stop, wake <-chan struct{}) {
			runCamera(client, id, newSink, stop, wake)
		},
		linger:        *linger,
		readerTimeout: *readerTimeout,
		fps:           nominalFPS,
		hubs:          map[string]*hub{},
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("[main] listen %s: %v", *listen, err)
	}
	srv := &http.Server{Handler: p.routes(), ReadHeaderTimeout: 10 * time.Second}
	safe.Go("serve", func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("[main] serve: %v", err)
		}
	})
	log.Printf("[main] serving MPEG-TS on http://%s/stream/<cameraID>, settings on /control/<cameraID>/", ln.Addr())

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	sig := <-sigCh
	log.Printf("[main] Received signal %v, shutting down...", sig)
	_ = srv.Close()
	p.shutdown()
	controlBrk.shutdown()
	log.Println("[main] Shutdown complete")
}

// discoverMu lets one camera at a time look for the P2P server, so the
// others use its result. A channel, so that a waiter can stop.
var discoverMu = make(chan struct{}, 1)

var errDiscoveryStopped = errors.New("discovery: stopped")

// discoverDevices is replaced in tests.
var discoverDevices = gwell.DiscoverDevices

// refreshDiscovery fetches a fresh token and finds the P2P server, from
// the cache or with device discovery. Results are stored in shared state
// for all camera goroutines to use. Discovery is a handshake too, so it
// waits for the spacing and starts it again when it ends.
func refreshDiscovery(client *wyzeShimClient, cameraID string, done <-chan struct{}) error {
	cred, err := client.GetCameraToken(cameraID)
	if err != nil {
		return fmt.Errorf("get token: %w", err)
	}

	token, err := gwell.ParseAccessToken(cred.AccessID, cred.AccessToken)
	if err != nil {
		return fmt.Errorf("parse token: %w", err)
	}

	select {
	case discoverMu <- struct{}{}:
	case <-done:
		return errDiscoveryStopped
	}
	defer func() { <-discoverMu }()
	server := cachedServer()
	if server != "" {
		log.Println("[main] Using cached P2P server address:", server)
		sharedMu.Lock()
		sharedToken = token
		sharedServer = server
		// Keep existing devices if we have them
		sharedMu.Unlock()
	} else {
		if !lockHandshake(cameraID, handshakes.videoReadyAt, done) {
			return errDiscoveryStopped
		}
		defer connectMu.Unlock()
		log.Println("[main] Running device discovery...")
		result, err := discoverDevices(token)
		handshakes.started(time.Now())
		if err != nil {
			return fmt.Errorf("discovery: %w", err)
		}
		log.Printf("[main] Discovery complete: server=%s, %d device(s)", result.ServerAddr, len(result.Devices))

		server = result.ServerAddr
		sharedMu.Lock()
		sharedToken = token
		sharedServer = server
		sharedDevices = result.Devices
		sharedMu.Unlock()
	}

	saveCache(&tokenCache{
		AccessID:    cred.AccessID,
		AccessToken: cred.AccessToken,
		ServerAddr:  server,
		CachedAt:    time.Now().Unix(),
		TTLSeconds:  int64((7 * 24 * time.Hour).Seconds()),
	})

	return nil
}

// cachedServer returns the P2P server address in the cache, or "" when
// there is none or the cache is too old.
func cachedServer() string {
	if cache := loadCache(); cache != nil && cache.isValid() {
		return cache.ServerAddr
	}
	return ""
}

// getSharedState returns a snapshot of the current shared state.
func getSharedState() (*gwell.AccessToken, string, []gwell.DeviceInfo) {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	return sharedToken, sharedServer, sharedDevices
}

// runCamera is the reconnect loop for a single camera. It runs until
// stop closes. A value on wake starts the next attempt now and sets the
// delay back to its base.
func runCamera(client *wyzeShimClient, cameraID string, newSink func() io.Writer, stop, wake <-chan struct{}) {
	delay := opts.reconnectDelay
	var lastMint time.Time
	lastStreamed := false

	// The first session needs the P2P server address. Discovery mints a
	// token too, so the loop does not mint another one at once.
	if _, server, _ := getSharedState(); server == "" {
		if err := refreshDiscovery(client, cameraID, stop); err != nil {
			log.Printf("[%s] Discovery failed: %v", cameraID, err)
		} else {
			lastMint = time.Now()
			lastStreamed = true
		}
	}

	for {
		select {
		case <-stop:
			return
		default:
		}

		// Mint a fresh token after a failed handshake or when the last
		// one is old. A session that streamed and then stalled does not
		// need a new token: minting one on every reconnect only adds a
		// Wyze API round trip (and load) to each recovery.
		var cred *shimAccessCredential
		var err error
		if lastStreamed && time.Since(lastMint) < tokenRefreshInterval {
			err = errTokenFresh
		} else {
			cred, err = client.GetCameraToken(cameraID)
			if err == nil {
				lastMint = time.Now()
			}
		}
		if err == errTokenFresh {
			// keep the current shared token
		} else if err != nil {
			log.Printf("[%s] Token fetch failed: %v, using shared token", cameraID, err)
		} else {
			newToken, err := gwell.ParseAccessToken(cred.AccessID, cred.AccessToken)
			if err != nil {
				log.Printf("[%s] Token parse failed: %v, using shared token", cameraID, err)
			} else {
				sharedMu.Lock()
				sharedToken = newToken
				sharedMu.Unlock()
			}
		}

		started := time.Now()
		streamed, err := streamCamera(client, cameraID, newSink(), stop)
		select {
		case <-stop:
			return
		default:
		}
		// A session that streamed and then stalled reconnects after the
		// base delay: the relay path is gone, a new session is the only
		// fix. Failed handshakes back off (x2, max 1m) so we do not hammer
		// the P2P server.
		if streamed {
			delay = opts.reconnectDelay
		} else {
			delay = min(delay*2, maxReconnectDelay)
		}
		lastStreamed = streamed
		log.Printf("[%s] session lasted %s (streamed=%v), next attempt in %s", cameraID, time.Since(started).Round(time.Second), streamed, delay)
		if err != nil {
			log.Printf("[%s] Stream error: %v", cameraID, err)
		}
		if err != nil && !streamed {
			if derr := refreshDiscovery(client, cameraID, stop); derr != nil {
				log.Printf("[%s] Re-discovery before reconnect failed: %v", cameraID, derr)
			}
		}

		select {
		case <-stop:
			return
		case <-wake:
			delay = opts.reconnectDelay
			log.Printf("[%s] Reconnecting now, on request", cameraID)
		case <-time.After(delay):
			log.Printf("[%s] Reconnecting...", cameraID)
		}
	}
}

// streamCamera runs a single streaming session for one camera, writing
// its H.264 to sink. It acquires connectMu to serialize the P2P
// handshake phase. It returns streamed=true when the session reached
// the streaming state.
func streamCamera(client *wyzeShimClient, cameraID string, sink io.Writer, stop <-chan struct{}) (streamed bool, err error) {
	info, err := client.GetDeviceInfo(cameraID)
	if err != nil {
		return false, fmt.Errorf("get device info: %w", err)
	}
	log.Printf("[%s] Starting stream: %s (LAN IP: %s)", cameraID, info.StreamName, info.LanIP)

	tracker := &writeTracker{inner: sink, stats: statsFor(cameraID)}
	defer tracker.Close()
	defer func() {
		in := tracker.bytesIn.Load()
		out := tracker.bytesOut.Load()
		log.Printf("[%s] session end: bytesIn=%d bytesOut=%d (delta=%d)", cameraID, in, out, int64(in)-int64(out))
	}()

	// One dump file per session, so reconnects do not overwrite each other.
	if opts.dumpDir != "" {
		if err := os.MkdirAll(opts.dumpDir, 0755); err != nil {
			log.Printf("[%s] dump: mkdir %s: %v (continuing without dump)", cameraID, opts.dumpDir, err)
		} else {
			path := filepath.Join(opts.dumpDir, fmt.Sprintf("%s-%d.h264", cameraID, time.Now().UnixMilli()))
			f, err := os.Create(path)
			if err != nil {
				log.Printf("[%s] dump: create %s: %v (continuing without dump)", cameraID, path, err)
			} else {
				log.Printf("[%s] dump: writing raw H.264 to %s", cameraID, path)
				tracker.dump = f
			}
		}
	}

	// === SERIALIZED SECTION ===
	// Only one camera does the P2P handshake at a time, handshakeGap
	// after the previous one, so sessions on the P2P server do not
	// interfere. Release the lock as soon as this camera streams or its
	// session ends, or after cameraStagger at the latest.
	var unlockOnce sync.Once
	unlock := func() {
		unlockOnce.Do(func() {
			connectMu.Unlock()
			log.Printf("[%s] Released connect lock", cameraID)
		})
	}
	log.Printf("[%s] Waiting for connect lock...", cameraID)
	if !lockHandshake(cameraID, handshakes.videoReadyAt, stop) {
		return false, nil
	}
	defer unlock()
	log.Printf("[%s] Acquired connect lock, starting P2P session", cameraID)
	handshakes.started(time.Now())
	controlBrk.videoStarting()

	token, serverAddr, devices := getSharedState()
	var streamedFlag atomic.Bool
	var sess *gwell.Session
	sess = gwell.NewSession(gwell.SessionConfig{
		Token:        token,
		ServerAddr:   serverAddr,
		CameraLanIP:  info.LanIP,
		DeviceName:   cameraID,
		H264Writer:   tracker,
		Devices:      devices,
		StallTimeout: opts.stallTimeout,

		FullDetectWait: tracker.stats.fullDetectWait.Load(),
		OnStreaming: func() {
			streamedFlag.Store(true)
			livePTZ.attach(cameraID, sess)
			// Give the P2P server a moment before the next handshake.
			time.AfterFunc(2*time.Second, unlock)
		},
	})
	defer func() {
		livePTZ.detach(cameraID, sess)
		streamed = streamedFlag.Load()
		tracker.stats.noteSession(err, sess.CutDetectWait(), tracker.bytesIn.Load())
	}()

	errCh := make(chan error, 1)
	safe.Go(safe.Name{cameraID, "session"}, func() {
		errCh <- sess.Run(cameraID)
	}, func() { errCh <- errSessionPanic })
	safe.Go(safe.Name{cameraID, "stagger"}, func() {
		time.Sleep(cameraStagger)
		unlock()
	})
	// === END SERIALIZED SECTION ===

	// Monitor: deadman switch and stop signal.
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	started := time.Now()

	for {
		select {
		case err := <-errCh:
			if err == nil {
				err = errors.New("stream loop exited")
			}
			return false, fmt.Errorf("session ended: %w", err)

		case <-stop:
			sess.Close()
			return false, nil

		case <-ticker.C:
			// A session that never sent a frame is timed from its start,
			// not from the wait for connectMu.
			last := tracker.lastWriteTime()
			if last.Before(started) {
				last = started
			}
			if time.Since(last) > opts.deadmanTimeout {
				sess.Close()
				return false, fmt.Errorf("deadman timeout: no stream data for %s", opts.deadmanTimeout)
			}
		}
	}
}

func loadCache() *tokenCache {
	data, err := os.ReadFile(cacheFilePath())
	if err != nil {
		return nil
	}
	var tc tokenCache
	if err := json.Unmarshal(data, &tc); err != nil {
		return nil
	}
	return &tc
}

func saveCache(tc *tokenCache) {
	path := cacheFilePath()
	dir := filepath.Dir(path)
	os.MkdirAll(dir, 0755)
	data, err := json.MarshalIndent(tc, "", "  ")
	if err != nil {
		log.Printf("[cache] Failed to marshal: %v", err)
		return
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		log.Printf("[cache] Failed to write %s: %v", path, err)
		return
	}
	log.Printf("[cache] Saved token cache to %s", path)
}
