// Package webui provides the HTTP server, REST API, and static WebUI.
package webui

import (
	"bufio"
	"context"
	"crypto/rand"
	"embed"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/alerts"
	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/gwellctl"
	"github.com/IDisposable/docker-wyze-bridge/internal/hacore"
	"github.com/IDisposable/docker-wyze-bridge/internal/issues"
	"github.com/IDisposable/docker-wyze-bridge/internal/lake"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

//go:embed static/*
var staticFS embed.FS

// SnapshotRequester triggers an on-demand capture-to-disk for a camera.
// Supplied by main.go via OnSnapshotRequest so the webui package stays
// decoupled from the snapshot package (which depends on us via SSE).
type SnapshotRequester func(ctx context.Context, camName string)

// DiscoverRequester triggers a bridge-wide Wyze API rediscovery.
// Supplied by main.go via OnDiscoverRequest so the webui stays
// decoupled from camera.Manager.
type DiscoverRequester func(ctx context.Context)

// PropertySetObserver hears about a camera property the WebUI set
// (flip, night vision...) so main.go can mirror it to MQTT.
type PropertySetObserver func(camName, property, value string)

// OnPropertySet registers the observer for WebUI property changes.
func (s *Server) OnPropertySet(fn PropertySetObserver) {
	s.onPropertySet = fn
}

// OnSettingsRead registers the observer for the settings that a page read from
// a camera, by property name, so main.go can mirror them to MQTT.
func (s *Server) OnSettingsRead(fn func(camName string, settings map[string]string)) {
	s.onSettingsRead = fn
}

// Server is the WebUI HTTP server.
//
// go2rtcAPI is late-bound: NewServer accepts nil so the WebUI can come
// up immediately (showing the UI, serving SSE, accepting the shim
// endpoints) while main() is still running Wyze discovery and booting
// go2rtc. Once go2rtc is ready, main() calls SetGo2RTCAPI to attach
// the client. Handlers that need it use s.go2rtc() and return 503 if
// the client isn't attached yet.
type Server struct {
	log       zerolog.Logger
	cfg       *config.Config
	camMgr    *camera.Manager
	go2rtcAPI atomic.Pointer[go2rtcmgr.APIClient]
	// ptz sends pan/tilt commands to go2rtc's /api/wyze/* control
	// endpoints. Built alongside go2rtcAPI so it shares URL + auth.
	ptz atomic.Pointer[wyzectl.Client]
	// alerts is the Wyze event mirror; nil hides the Alerts page.
	alerts    *alerts.Manager
	sseHub    *SSEHub
	auth      *AuthMiddleware
	shimKey   string // requireShimKey
	srv       *http.Server
	version   string
	startTime time.Time
	// rootCtx ties fire-and-forget handler goroutines to bridge
	// shutdown. Set via SetRootContext; defaults to context.Background.
	rootCtx        context.Context
	onSnapReq      SnapshotRequester
	onDiscoverReq  DiscoverRequester
	mars           MarsTokenMinter
	cloud          CloudCommander
	gwell          camcmd.Gwell // nil when GWELL_ENABLED is off
	onPropertySet  PropertySetObserver
	onSettingsRead func(camName string, settings map[string]string)
	lanResolver    LanResolverInfo
	gwellPanics    atomic.Pointer[func() PanicSummary]
	onvif          atomic.Pointer[ONVIF]
	// sidecars are the restart buttons on the metrics page; see sidecars.go.
	sidecarMu sync.Mutex
	sidecars  []Sidecar
	// layouts holds the dashboard tile order + lock; see layout.go.
	layouts layoutStore
	// addon holds the add-on slug for /dashboard.yaml links; see dashboard.go.
	addon addonSlug
	// streamCams is the HA stream camera manager; nil when off.
	streamCams *hacore.StreamCameras
	// sockets holds the open /ws proxy connections by camera; see proxy.go.
	sockets wsSockets
	// snapshots holds the one go2rtc frame request in flight per
	// camera; see handleSnapshot.
	snapshots snapshotCalls
	// pictures is the last snapshot of each camera ([]byte by name), for a
	// tile that must not wake its camera.
	pictures sync.Map
	kvs      KVSStreamProvider
	lake     LakeProvider
	openLake lakeOpener
	// lakeRemote has the live Lake sessions, for pan/tilt and the siren.
	lakeRemote *lake.Remote
	issues     *issues.Registry // optional
	// Metrics data sources — all optional so tests and partial-setup
	// paths (bring-up before every subsystem wires in) stay legal.
	recMgr   RecordingObserver
	storage  StorageObserver
	apiStats EndpointStatsProvider
	events   *EventLog
	// authPhoneID returns the current Wyze PhoneID for /kvs-config
	// responses. Optional — nil leaves phone_id empty, which whep_proxy
	// tolerates.
	authPhoneID func() string
}

// RecordingObserver surfaces the bits of recording.Manager the metrics
// page needs — scoped to an interface so webui doesn't have to import
// the recording package (breaks a potential cycle; recording already
// imports config, and main.go builds both).
type RecordingObserver interface {
	IsRecording(camName string) bool
	ActiveRecorders() []string
	SessionBytes(camName string) int64
}

// StorageObserver is the read-side of the StorageSampler.
type StorageObserver interface {
	TotalBytes() int64
	PerCamera() map[string]int64
	LastRefresh() time.Time
}

// EndpointStatsProvider exposes the Wyze API client's per-endpoint
// call-stat snapshot.
type EndpointStatsProvider interface {
	EndpointStats() []wyzeapi.EndpointStats
}

// SetMetricsSources wires the four pluggable observability sources
// used by the /metrics page and /api/metrics endpoint. Any nil is
// ignored gracefully — the page renders what it has.
func (s *Server) SetMetricsSources(rec RecordingObserver, storage StorageObserver, apiStats EndpointStatsProvider, events *EventLog) {
	s.recMgr = rec
	s.storage = storage
	s.apiStats = apiStats
	s.events = events
}

// Events returns the event log (or nil if not configured). Callers
// that record events (e.g. the state-change callback) use this to
// get a handle for Record() without re-plumbing.
func (s *Server) Events() *EventLog {
	return s.events
}

// Options bundles every startup-time dependency the Server needs.
// Late-bound deps (go2rtc API, metrics sources, the snapshot/discover
// callbacks) stay as Set* methods because they're constructed after
// the server is already listening.
type Options struct {
	Config      *config.Config         // required
	CameraMgr   *camera.Manager        // required
	Version     string                 // required
	Log         zerolog.Logger         // required
	RootCtx     context.Context        // optional; defaults to context.Background
	Issues      *issues.Registry       // optional; nil-safe
	Mars        MarsTokenMinter        // optional; nil → CameraToken endpoint returns 503
	KVS         KVSStreamProvider      // optional; nil → KVS shim returns 503
	Lake        LakeProvider           // optional; when nil, the Lake shim returns 503
	LakeRemote  *lake.Remote           // optional; pan/tilt of the Lake cameras, shared with MQTT and ONVIF
	Waypoints   wyzeapi.WaypointSource // optional; nil means no waypoints on the Gwell cameras
	AuthPhoneID func() string          // optional; nil → empty ClientId in KVS payload
	Cloud       CloudCommander         // optional; nil → camera property/reboot endpoints return 503
}

// LanResolverInfo is what the detail page's Network box shows about
// the LAN IP resolver: which engine it's running on. Satisfied by
// *lanresolve.Resolver.
type LanResolverInfo interface {
	Engine() string
}

// SetLanResolver tells the detail page which resolver engine is
// running. Not set (or LAN_IP_RESOLVE=false) renders as "off".
func (s *Server) SetLanResolver(r LanResolverInfo) {
	s.lanResolver = r
}

// CloudCommander is the slice of the Wyze API client the camera
// controls need: set a cloud property, run an action. Satisfied by
// *wyzeapi.Client; an interface so tests can fake it.
type CloudCommander interface {
	SetProperty(cam wyzeapi.CameraInfo, pid, pvalue string) error
	RunAction(cam wyzeapi.CameraInfo, action string) error
	SetDeviceSetting(cam wyzeapi.CameraInfo, name, value string) error
	MoveGarageDoor(cam wyzeapi.CameraInfo, open bool) error
}

// NewServer constructs a Server from Options. go2rtc, metrics
// sources, and snapshot/discover callbacks are attached later via
// their Set/On methods because they're built downstream.
func NewServer(opts Options) *Server {
	s := &Server{
		log:         opts.Log,
		cfg:         opts.Config,
		camMgr:      opts.CameraMgr,
		sseHub:      NewSSEHub(opts.Log),
		version:     opts.Version,
		startTime:   time.Now(),
		rootCtx:     opts.RootCtx,
		issues:      opts.Issues,
		mars:        opts.Mars,
		cloud:       opts.Cloud,
		kvs:         opts.KVS,
		lake:        opts.Lake,
		openLake:    openLake,
		lakeRemote:  opts.LakeRemote,
		authPhoneID: opts.AuthPhoneID,
		shimKey:     rand.Text(),
	}
	if s.lakeRemote == nil {
		s.lakeRemote = lake.NewRemote(nil)
	}
	if s.rootCtx == nil {
		s.rootCtx = context.Background()
	}
	if opts.Config.GwellEnabled {
		s.gwell = gwellctl.New(opts.Config.GwellProxyPort(), opts.Waypoints)
	}
	s.auth = NewAuthMiddleware(
		opts.Config.BridgeAuth,
		opts.Config.BridgeUsername,
		opts.Config.BridgePassword,
		opts.Config.BridgeAPIToken,
	)
	if opts.Config.HAAddon {
		s.auth.TrustHAIngress()
	}
	return s
}

// SetGo2RTCAPI attaches (or replaces) the go2rtc API client. Safe to
// call concurrently. Handlers that need the client pick it up on their
// next request via s.go2rtc().
func (s *Server) SetGo2RTCAPI(api *go2rtcmgr.APIClient) {
	s.go2rtcAPI.Store(api)
	if api == nil {
		s.ptz.Store(nil)
		return
	}
	ctl := wyzectl.NewClient(api.BaseURL(), s.log.With().Str("c", "wyzectl").Logger())
	ctl.SetBasicAuth(api.BasicAuthCreds())
	if s.camMgr != nil {
		ctl.SetStreams(s.camMgr.ControlStream)
		ctl.SetInvert(s.camMgr.PTZInverter())
	}
	s.ptz.Store(ctl)
}

// go2rtc returns the currently-attached API client, or nil if not
// yet attached.
func (s *Server) go2rtc() *go2rtcmgr.APIClient {
	return s.go2rtcAPI.Load()
}

// SSE returns the SSE hub for sending events.
func (s *Server) SSE() *SSEHub {
	return s.sseHub
}

// OnSnapshotRequest registers a callback that fires when the WebUI's
// snapshot button is clicked. main.go wires this to snapMgr.CaptureOne.
// Nil is safe — the button just returns 503 until the hook is attached.
func (s *Server) OnSnapshotRequest(fn SnapshotRequester) {
	s.onSnapReq = fn
}

// OnDiscoverRequest registers a callback that fires when the WebUI's
// rediscover button (or POST /api/discover) is invoked. main.go wires
// this to runDiscover — which does a Wyze API refresh + ConnectAll
// and writes an Event to the metrics log.
func (s *Server) OnDiscoverRequest(fn DiscoverRequester) {
	s.onDiscoverReq = fn
}

// StartTime returns when the server was created.
func (s *Server) StartTime() time.Time {
	return s.startTime
}

// Start begins serving HTTP.
func (s *Server) Start() error {
	s.srv = &http.Server{
		Addr:         fmt.Sprintf(":%d", s.cfg.BridgePort),
		Handler:      safe.Handler("webui", s.handler()),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	s.log.Info().Int("port", s.cfg.BridgePort).Msg("WebUI server starting")
	return s.srv.ListenAndServe()
}

// handler is the server's full request path: CORS, logging, routes.
func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	return s.corsMiddleware(s.logMiddleware(mux))
}

// Shutdown gracefully stops the server.
func (s *Server) Shutdown(ctx context.Context) error {
	s.sseHub.Close()
	return s.srv.Shutdown(ctx)
}

// logMiddleware wraps a handler with request logging.
func (s *Server) logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &responseWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(rw, r)
		s.log.Debug().
			Str("method", r.Method).
			Str("path", r.URL.Path).
			Int("status", rw.status).
			Dur("duration", time.Since(start)).
			Msg("http request")
	})
}

// corsMiddleware adds permissive CORS headers so the WebUI can be
// called from other origins (e.g. Home Assistant dashboards embedding
// a camera card, or direct API use from other tools).
func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type responseWriter struct {
	http.ResponseWriter
	status int
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.status = code
	rw.ResponseWriter.WriteHeader(code)
}

// Unwrap gives http.ResponseController the underlying ResponseWriter.
func (rw *responseWriter) Unwrap() http.ResponseWriter { return rw.ResponseWriter }

// Flush passes through to the underlying ResponseWriter's Flusher.
// Required for SSE — without this, the type assertion `w.(http.Flusher)`
// in the SSE handler fails and returns 500.
func (rw *responseWriter) Flush() {
	if f, ok := rw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack passes through to the underlying ResponseWriter's Hijacker.
// Required for WebSocket upgrade — without this, the type assertion
// `w.(http.Hijacker)` in the WS proxy fails and the connection dies.
func (rw *responseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := rw.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func (s *Server) registerRoutes(mux *http.ServeMux) {
	// Static files
	staticSub, _ := fs.Sub(staticFS, "static")
	fileServer := http.FileServer(http.FS(staticSub))
	mux.Handle("/static/", http.StripPrefix("/static/", fileServer))

	// Pages
	mux.HandleFunc("/", s.auth.Wrap(s.handleIndex))
	mux.HandleFunc("/camera/", s.auth.Wrap(s.handleCameraPage))
	mux.HandleFunc("/alerts", s.auth.Wrap(s.handleAlertsPage))
	mux.HandleFunc("/alerts/media/", s.auth.Wrap(s.handleAlertMedia))
	mux.HandleFunc("/api/alerts", s.auth.Wrap(s.handleAPIAlerts))
	mux.HandleFunc("/settings", s.auth.Wrap(s.handleSettingsPage))

	// Favicon (served from embedded icon.png, no auth required)
	mux.HandleFunc("/favicon.ico", s.handleFavicon)

	// REST API
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/version", s.handleVersion)
	mux.HandleFunc("/api/cameras", s.auth.Wrap(s.handleAPICameras))
	mux.HandleFunc("/api/cameras/", s.auth.Wrap(s.handleAPICameraAction))
	mux.HandleFunc("/api/discover", s.auth.Wrap(s.handleAPIDiscover))
	mux.HandleFunc("/api/sidecars/", s.auth.Wrap(s.handleAPISidecar))
	mux.HandleFunc("/api/ignored", s.auth.Wrap(s.handleAPIIgnored))
	mux.HandleFunc("/api/ignored/", s.auth.Wrap(s.handleAPIIgnoredAction))
	mux.HandleFunc("/api/layout", s.auth.Wrap(s.handleAPILayout))
	mux.HandleFunc("/api/settings", s.auth.Wrap(s.handleAPISettings))
	mux.HandleFunc("/api/excluded", s.auth.Wrap(s.handleAPIExcluded))
	mux.HandleFunc("/api/onvif/port", s.auth.Wrap(s.handleAPIONVIFPort))
	mux.HandleFunc("/api/snapshot/", s.auth.Wrap(s.handleSnapshot))
	mux.HandleFunc("/api/streams", s.auth.Wrap(s.handleStreamsM3U8))
	mux.HandleFunc("/api/streams/", s.auth.Wrap(s.handleStreamM3U8))
	mux.HandleFunc("/api/metrics", s.auth.Wrap(s.handleMetricsJSON))

	// Observability pages
	mux.HandleFunc("/metrics", s.auth.Wrap(s.handleMetricsPage))
	mux.HandleFunc("/metrics.prom", s.handlePrometheus) // typically unauthenticated for scrapers
	mux.HandleFunc("/dashboard.yaml", s.auth.Wrap(s.handleDashboardYAML))

	// SSE
	mux.HandleFunc("/events", s.auth.Wrap(s.sseHub.ServeHTTP))

	// HLS proxy — forwards /hls/{cam}.m3u8 + segments through our bridge
	// so the browser makes a same-origin request (no CORS preflight) and
	// our CORS middleware controls the response headers.
	mux.HandleFunc("/hls/", s.auth.Wrap(s.handleHLSProxy))

	// WebRTC/MSE WebSocket proxy — /ws?src={cam} → go2rtc /api/ws?src={cam}.
	// Used by <video-rtc> on both the grid and detail pages. Holding this
	// socket open keeps the go2rtc producer alive, which is what lets the
	// grid show live video without reconnect churn.
	mux.HandleFunc("/ws", s.auth.Wrap(s.handleWSProxy))

	// Backward-compat aliases
	mux.HandleFunc("/cams.m3u8", s.auth.Wrap(s.handleStreamsM3U8))
	mux.HandleFunc("/stream/", s.auth.Wrap(s.handleStreamM3U8))

	// wyze-shim for the gwell-proxy sidecar. It gives out Mars credentials,
	// so it needs the key of this run. See internal/webui/shim.go.
	mux.HandleFunc("/internal/wyze/Camera/CameraList", s.requireShimKey(s.handleShimCameraList))
	mux.HandleFunc("/internal/wyze/Camera/DeviceInfo", s.requireShimKey(s.handleShimDeviceInfo))
	mux.HandleFunc("/internal/wyze/Camera/CameraToken", s.requireShimKey(s.handleShimCameraToken))
	// /internal/wyze/webrtc/<streamID> is a one-shot bootstrap that
	// go2rtc's native `#format=wyze` handler fetches when about to
	// dial Wyze's KVS signaling server. Loopback-only — the response
	// carries short-lived Wyze-scoped TURN credentials.
	mux.HandleFunc("/internal/wyze/webrtc/", requireLoopback(s.handleShimKVSSignaling))
	// /internal/wyze/lake/<cam> is the signaling websocket of go2rtc's
	// `#format=lake` source.
	mux.HandleFunc("/internal/wyze/lake/", requireLoopback(s.handleShimLakeSignaling))
}
