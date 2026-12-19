// Package main is the Wyze Gwell P2P proxy — the bridge-side sidecar
// that speaks Wyze's Gwell/IoTVideo protocol to GW_* cameras (Doorbell
// Pro, OG, OG 3X, Doorbell Duo) and publishes H.264 via RTSP PUSH to
// our loopback go2rtc.
//
// Ported (with import path swaps) from the `cmd/gwell-proxy/main.go`
// of wlatic/hacky-wyze-gwell at SHA bilbaraski/hacky-wyze-gwell@c930a32
// (that fork has the cmd/ directory upstream's main branch is missing
// at pinned SHA 9c1b99f8 — see internal/gwell/upstream/README.md).
//
// Architectural divergence from the upstream fork:
//   - pkg/wyze (upstream's client for a companion Python wyze-api
//     service) is replaced by a local HTTP client in wyzeshim.go that
//     hits our bridge's internal shim endpoints. Our bridge owns the
//     Wyze cloud auth — the shim just re-exposes it in the shape the
//     proxy expects so the port below stays verbatim.
//   - Default API URL points at our bridge's localhost shim, not a
//     separate macvlan-addressed wyze-api container.
//   - Default RTSP target is go2rtc on :8554 (RTSP PUSH compatible
//     with mediamtx's dialect).
//   - cacheFile respects STATE_DIR so token_cache.json persists
//     alongside wyze-bridge.state.json.
//
// v2 upstream notes preserved:
// - Serialized P2P session setup via connectMu to prevent cross-session interference
// - Fresh discovery on reconnect when both cameras are down
// - Proper 15s stagger between all session setups, not just initial start
// - DeviceName set to cameraID for correct device targeting
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/gwell"
	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/upstream/stream"
)

const (
	tokenRefreshInterval = 1 * time.Hour
	cameraStagger        = 15 * time.Second
	reconnectDelay       = 10 * time.Second
	maxReconnectDelay    = 1 * time.Minute
)

var errTokenFresh = errors.New("token still fresh")

// proxyOpts holds the reconnect tuning flags.
type proxyOpts struct {
	stallTimeout   time.Duration
	reconnectDelay time.Duration
	keepPublisher  bool
}

var opts proxyOpts

// connectMu serializes P2P session setup across all cameras.
// The GWell P2P server gets confused when multiple sessions from the same
// account do InitInfoMsg simultaneously — frames leak between sessions,
// causing "bad count" decryption failures. Only one camera should be in
// the connect→certify→initInfo→subscribe→calling phase at a time.
var connectMu sync.Mutex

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

// writeTracker wraps the ffmpeg publisher's stdin to (a) track the
// last-write time atomically for the deadman switch, (b) optionally
// tee every byte to a local file so we can inspect the raw H.264
// Annex B stream offline with ffprobe (enable via --dump-h264 <dir>),
// and (c) accumulate bytesIn/bytesOut so the session-end summary can
// answer "did we get any video at all?" in one log line.
type writeTracker struct {
	inner     io.Writer      // ffmpeg stdin, or the NAL escaper in front of it
	dump      io.WriteCloser // nil when --dump-h264 isn't set
	lastWrite atomic.Int64   // unix nano
	bytesIn   atomic.Uint64  // raw bytes received from the P2P pipeline
	bytesOut  atomic.Uint64  // bytes actually forwarded to ffmpeg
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

// Close releases the dump file if one was open. Called from the caller
// when the session tears down. Safe to call repeatedly.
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

// escapeNAL puts a nalEscaper in front of ffmpeg (-escape-nal).
var escapeNAL bool

func main() {
	// Configuration flows from the parent wyze-bridge process as CLI
	// flags — the bridge already knows every value it needs to hand us
	// (its own webui host+port for the shim URL, its managed go2rtc's
	// RTSP listener). No env-var fallback: if anyone runs this binary
	// standalone they're opting into setting these explicitly.
	apiURL := flag.String("shim-url", "", "URL of the bridge's wyze-shim, e.g. http://127.0.0.1:5080/internal/wyze")
	rtspHost := flag.String("rtsp-host", "127.0.0.1", "host of the RTSP server we PUSH to (go2rtc)")
	rtspPort := flag.Int("rtsp-port", 8554, "port of the RTSP server we PUSH to")
	dumpDir := flag.String("dump-h264", "", "if set, tee raw H.264 bytes per-camera into <dir>/<cam>-<unix-ms>.h264 for offline analysis")
	ffmpegLogLevel := flag.String("ffmpeg-loglevel", "warning", "ffmpeg -loglevel (quiet/panic/fatal/error/warning/info/verbose/debug/trace); debug spams thousands of lines/second")
	deadmanTimeout := flag.Duration("deadman-timeout", 30*time.Second, "max no-data interval before forcing reconnect")
	flag.BoolVar(&escapeNAL, "escape-nal", true, "rewrite each H.264 NAL unit with valid emulation prevention bytes and drop invalid units and frames before ffmpeg; Wyze Cam OG slices carry unescaped zero runs that hardware decoders (Apple VideoToolbox in Chrome/Safari) reject")
	flag.DurationVar(&opts.stallTimeout, "stall-timeout", 0, "end a session when no media arrives for this long after streaming starts (0 = rely on -deadman-timeout only); a stalled relay never recovers, so a few seconds gives a fast reconnect")
	flag.DurationVar(&opts.reconnectDelay, "reconnect-delay", reconnectDelay, "wait between a session end and the next attempt (doubles on consecutive failed handshakes, max 1m)")
	flag.BoolVar(&opts.keepPublisher, "keep-publisher", false, "keep the ffmpeg RTSP publisher (and so the go2rtc producer) alive across P2P reconnects; viewers see a short freeze instead of a stream restart")
	statusFD := flag.Int("status-fd", 0, "if set, write a JSON status line with per-camera data counters to this inherited fd every 10s")
	flag.Parse()
	if *statusFD > 0 {
		go runStatus(openStatusFD(*statusFD))
	}
	log.Printf("[main] deadman=%s stall=%s reconnect-delay=%s keep-publisher=%v", *deadmanTimeout, opts.stallTimeout, opts.reconnectDelay, opts.keepPublisher)

	log.SetFlags(log.Ldate | log.Ltime | log.Lmicroseconds)
	log.Println("[main] Wyze GWell P2P proxy starting")

	if *apiURL == "" {
		log.Fatalf("[main] --shim-url is required")
	}

	log.Printf("[main] shim=%s RTSP=%s:%d", *apiURL, *rtspHost, *rtspPort)

	client := newWyzeShimClient(*apiURL)

	// Poll the shim until at least one Gwell camera is registered.
	// Two independent reasons the list can be empty temporarily:
	//   1. Bridge is still doing its first Wyze discovery pass
	//   2. User has GWELL_ENABLED=true but no GW_* cameras on their
	//      account yet (e.g. they're buying one tomorrow)
	// Don't fatal in either case — the bridge's supervision loop
	// treats fatal-exit as a crash and restart-storms. Patient
	// polling is the right semantics.
	log.Println("[main] Waiting for Gwell cameras via shim...")
	var cameraIDs []string
	for {
		ids, err := client.GetCameraList()
		if err != nil {
			log.Printf("[main] shim GetCameraList: %v (retrying)", err)
		} else if len(ids) == 0 {
			log.Printf("[main] shim reports 0 Gwell cameras (retrying in 30s)")
		} else {
			cameraIDs = ids
			log.Printf("[main] Found %d camera(s): %v", len(ids), ids)
			break
		}
		time.Sleep(30 * time.Second)
	}

	// Initial discovery
	if err := refreshDiscovery(client, cameraIDs[0], false); err != nil {
		log.Fatalf("[main] Initial discovery failed: %v", err)
	}

	// Set up signal handling
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)

	// Start per-camera goroutines with stagger
	var wg sync.WaitGroup
	stopCh := make(chan struct{})

	for _, camID := range cameraIDs {
		statsFor(camID)
	}
	for i, camID := range cameraIDs {
		if i > 0 {
			log.Printf("[main] Staggering camera start (%s)...", cameraStagger)
			time.Sleep(cameraStagger)
		}

		wg.Add(1)
		go func(cameraID string) {
			defer wg.Done()
			runCamera(client, cameraID, *rtspHost, *rtspPort, *dumpDir, *ffmpegLogLevel, *deadmanTimeout, stopCh)
		}(camID)
	}

	// Token refresh loop
	go func() {
		ticker := time.NewTicker(tokenRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				log.Println("[main] Refreshing token...")
				if err := refreshDiscovery(client, cameraIDs[0], false); err != nil {
					log.Printf("[main] Token refresh failed: %v", err)
				} else {
					log.Println("[main] Token refreshed (will apply on next reconnect)")
				}
			case <-stopCh:
				return
			}
		}
	}()

	// Wait for signal
	sig := <-sigCh
	log.Printf("[main] Received signal %v, shutting down...", sig)
	close(stopCh)
	wg.Wait()
	log.Println("[main] Shutdown complete")
}

// refreshDiscovery fetches a fresh token and runs device discovery.
// Results are stored in shared state for all camera goroutines to use.
func refreshDiscovery(client *wyzeShimClient, anyCameraID string, forceDiscover bool) error {
	cred, err := client.GetCameraToken(anyCameraID)
	if err != nil {
		return fmt.Errorf("get token: %w", err)
	}

	token, err := gwell.ParseAccessToken(cred.AccessID, cred.AccessToken)
	if err != nil {
		return fmt.Errorf("parse token: %w", err)
	}

	// Try cache first unless caller explicitly requests a fresh discovery.
	cache := loadCache()
	if !forceDiscover && cache != nil && cache.isValid() && cache.ServerAddr != "" {
		log.Println("[main] Using cached P2P server address:", cache.ServerAddr)
		sharedMu.Lock()
		sharedToken = token
		sharedServer = cache.ServerAddr
		// Keep existing devices if we have them
		sharedMu.Unlock()
	} else {
		if forceDiscover {
			log.Println("[main] Force discovery requested; bypassing cache")
		}
		log.Println("[main] Running device discovery...")
		result, err := gwell.DiscoverDevices(token)
		if err != nil {
			return fmt.Errorf("discovery: %w", err)
		}
		log.Printf("[main] Discovery complete: server=%s, %d device(s)", result.ServerAddr, len(result.Devices))

		sharedMu.Lock()
		sharedToken = token
		sharedServer = result.ServerAddr
		sharedDevices = result.Devices
		sharedMu.Unlock()
	}

	saveCache(&tokenCache{
		AccessID:    cred.AccessID,
		AccessToken: cred.AccessToken,
		ServerAddr:  sharedServer,
		CachedAt:    time.Now().Unix(),
		TTLSeconds:  int64((7 * 24 * time.Hour).Seconds()),
	})

	return nil
}

// getSharedState returns a snapshot of the current shared state.
func getSharedState() (*gwell.AccessToken, string, []gwell.DeviceInfo) {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	return sharedToken, sharedServer, sharedDevices
}

// runCamera is the reconnect loop for a single camera.
func runCamera(client *wyzeShimClient, cameraID string,
	rtspHost string, rtspPort int, dumpDir string, ffmpegLogLevel string, deadmanTimeout time.Duration, stopCh chan struct{}) {

	pub := &publisher{}
	defer pub.close()
	delay := opts.reconnectDelay
	var lastMint time.Time
	lastStreamed := false
	for {
		select {
		case <-stopCh:
			log.Printf("[%s] Stop signal received", cameraID)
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
		streamed, err := streamCamera(client, cameraID, pub, rtspHost, rtspPort, dumpDir, ffmpegLogLevel, deadmanTimeout, stopCh)
		if !opts.keepPublisher {
			pub.close()
		}
		// A session that streamed and then stalled reconnects after the
		// base delay: the relay path is gone, a new session is the only
		// fix. Failed handshakes back off (x2, max 1m) so we do not hammer
		// the P2P server.
		if streamed {
			delay = opts.reconnectDelay
		} else {
			delay *= 2
			if delay > maxReconnectDelay {
				delay = maxReconnectDelay
			}
		}
		lastStreamed = streamed
		log.Printf("[%s] session lasted %s (streamed=%v), next attempt in %s", cameraID, time.Since(started).Round(time.Second), streamed, delay)
		if err != nil {
			log.Printf("[%s] Stream error: %v", cameraID, err)
			log.Printf("[%s] reconnect reason: stream_error", cameraID)
		}
		if err != nil && !streamed {
			if derr := refreshDiscovery(client, cameraID, false); derr != nil {
				log.Printf("[%s] Re-discovery before reconnect failed: %v", cameraID, derr)
			}
		}

		select {
		case <-stopCh:
			return
		case <-time.After(delay):
			log.Printf("[%s] Reconnecting...", cameraID)
		}
	}
}

// streamCamera runs a single streaming session for one camera.
// It acquires connectMu to serialize the P2P handshake phase.
// It returns streamed=true when the session reached the streaming state.
func streamCamera(client *wyzeShimClient, cameraID string, pub *publisher,
	rtspHost string, rtspPort int, dumpDir string, ffmpegLogLevel string, deadmanTimeout time.Duration, stopCh chan struct{}) (streamed bool, err error) {

	// Get device info for stream name and LAN IP
	info, err := client.GetDeviceInfo(cameraID)
	if err != nil {
		return false, fmt.Errorf("get device info: %w", err)
	}

	streamName := info.StreamName
	if streamName == "" {
		streamName = cameraID
	}
	streamPath := streamName
	// Bridge convention: stream paths land at rtsp://go2rtc:8554/<name>
	// directly (no "live/" prefix that upstream mediamtx convention used).
	// If your go2rtc is configured to expect a prefix, set GWELL_STREAM_PREFIX.
	if prefix := os.Getenv("GWELL_STREAM_PREFIX"); prefix != "" && !strings.HasPrefix(streamPath, prefix) {
		streamPath = prefix + streamPath
	}

	log.Printf("[%s] Starting stream: %s (LAN IP: %s)", cameraID, streamPath, info.LanIP)

	// Start (or reuse) the ffmpeg publisher
	ffmpeg, err := pub.get(streamPath, rtspHost, rtspPort, ffmpegLogLevel, publishFPS(cameraID))
	if err != nil {
		return false, fmt.Errorf("start ffmpeg: %w", err)
	}

	// writeTracker feeds bytes straight to ffmpeg, optionally teeing
	// them to --dump-h264 for offline ffprobe inspection, while
	// tracking last-write time for the deadman switch and byte counts
	// for the session-end summary.
	// The escaper is per session: a partial NAL unit left by a dead
	// session is dropped, not glued to the next session's first bytes.
	var sink io.Writer = ffmpeg
	if escapeNAL {
		sink = newNALEscaper(ffmpeg)
	}
	tracker := &writeTracker{inner: sink, stats: statsFor(cameraID)}
	defer tracker.Close()
	// Session-end summary — one log line tells you whether the session
	// produced any video without having to `stat` the dump file.
	defer func() {
		in := tracker.bytesIn.Load()
		out := tracker.bytesOut.Load()
		log.Printf("[%s] session end: bytesIn=%d bytesOut=%d (delta=%d)", cameraID, in, out, int64(in)-int64(out))
	}()

	// Optional raw-H.264 dump for offline ffprobe inspection. One file
	// per session, timestamped so successive reconnects don't clobber
	// each other — analyze any of them to confirm the camera stream is
	// well-formed before we blame ffmpeg/go2rtc downstream.
	if dumpDir != "" {
		if err := os.MkdirAll(dumpDir, 0755); err != nil {
			log.Printf("[%s] dump: mkdir %s: %v (continuing without dump)", cameraID, dumpDir, err)
		} else {
			path := filepath.Join(dumpDir, fmt.Sprintf("%s-%d.h264", cameraID, time.Now().UnixMilli()))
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
	// Acquire the connect mutex so only one camera is doing the P2P
	// handshake at a time. This prevents cross-session interference
	// on the P2P server.
	log.Printf("[%s] Waiting for connect lock...", cameraID)
	connectMu.Lock()
	log.Printf("[%s] Acquired connect lock, starting P2P session", cameraID)

	token, serverAddr, devices := getSharedState()

	// Release the handshake lock as soon as this camera streams (or
	// after cameraStagger at the latest) so the other cameras do not
	// wait the full stagger on every reconnect.
	var unlockOnce sync.Once
	unlock := func() {
		unlockOnce.Do(func() {
			connectMu.Unlock()
			log.Printf("[%s] Released connect lock", cameraID)
		})
	}
	var streamedFlag atomic.Bool
	sess := gwell.NewSession(gwell.SessionConfig{
		Token:        token,
		ServerAddr:   serverAddr,
		CameraLanIP:  info.LanIP,
		DeviceName:   cameraID,
		H264Writer:   tracker,
		Devices:      devices,
		StallTimeout: opts.stallTimeout,
		OnStreaming: func() {
			streamedFlag.Store(true)
			// Give the P2P server a moment before the next handshake.
			time.AfterFunc(2*time.Second, unlock)
		},
	})
	defer func() { streamed = streamedFlag.Load() }()

	// Run the session — it will go through connect, certify, initInfo,
	// subscribe, calling, and then enter streamLoop. We release the
	// lock after a delay to let the handshake complete before the next
	// camera tries.
	errCh := make(chan error, 1)
	go func() {
		errCh <- sess.Run(cameraID)
	}()

	// Wait for either: streaming started (give it time), error, or stop
	// Release the lock after the stagger delay so the next camera can go
	go func() {
		time.Sleep(cameraStagger)
		unlock()
	}()
	// === END SERIALIZED SECTION ===

	// Monitor: deadman switch + ffmpeg health + stop signal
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

		case <-stopCh:
			sess.Close()
			return false, nil

		case <-ticker.C:
			// Check ffmpeg health
			if !ffmpeg.Alive() {
				sess.Close()
				pub.close()
				return false, fmt.Errorf("ffmpeg process died")
			}

			// Deadman switch: no data for too long. A session that
			// never sent a frame is timed from its start, not from
			// the wait for connectMu.
			last := tracker.lastWriteTime()
			if last.Before(started) {
				last = started
			}
			if time.Since(last) > deadmanTimeout {
				sess.Close()
				return false, fmt.Errorf("deadman timeout: no stream data for %s", deadmanTimeout)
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

// publisher owns one camera's ffmpeg RTSP publisher. With
// -keep-publisher it outlives P2P sessions, so the go2rtc producer (and
// every HLS/WebRTC viewer on it) survives a reconnect.
type publisher struct {
	ff *stream.FFmpegPublisher
}

func (p *publisher) get(streamPath, rtspHost string, rtspPort int, logLevel string, fps int) (*stream.FFmpegPublisher, error) {
	if p.ff != nil && p.ff.Alive() {
		return p.ff, nil
	}
	p.close()
	ff, err := stream.StartFFmpegPublisher(streamPath, rtspHost, rtspPort, logLevel, fps)
	if err != nil {
		return nil, err
	}
	p.ff = ff
	return ff, nil
}

func (p *publisher) close() {
	if p.ff != nil {
		p.ff.Close()
		p.ff = nil
	}
}

// publishFPS returns the frame rate ffmpeg stamps on a camera's stream.
// The Window Cam sends 20 fps; at -r 15 every third frame gets a 1-tick
// duration.
func publishFPS(cameraID string) int {
	if strings.HasPrefix(cameraID, "GW_WC") {
		return 20
	}
	return 15
}
