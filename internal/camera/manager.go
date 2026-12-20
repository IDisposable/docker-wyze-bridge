package camera

import (
	"context"
	"fmt"
	"net"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// StateChangeFunc is called when a camera's state changes.
type StateChangeFunc func(cam *Camera, oldState, newState State)

// Manager manages all cameras, their state machines, and integration with go2rtc.
//
// The go2rtc field is late-bound: main() can construct the Manager
// (and call Discover) before go2rtc is running, then inject the API
// client via SetGo2RTCAPI once go2rtc is ready. Any Manager operation
// that needs go2rtc before it's attached is a no-op that logs a warning
// rather than panicking on a nil pointer.
type Manager struct {
	log     zerolog.Logger
	cfg     *config.Config
	api     *wyzeapi.Client
	go2rtc  atomic.Pointer[go2rtcmgr.APIClient]
	filter  *Filter
	cameras map[string]*Camera // keyed by normalized name
	// copies maps a go2rtc stream that only re-serves a camera's
	// stream (a dashboard panel's ffmpeg leg, say) to that camera, so
	// go2rtc's errors about the copy reach the camera. Rebuilt from
	// the stream table on every health poll; see noteCopyStreams.
	copies   map[string]string
	mu       sync.RWMutex
	onChange StateChangeFunc
	// onChronicError fires once when a camera's error count first
	// crosses chronicErrorThreshold; onChronicRecover fires when that
	// same camera reaches StateStreaming again.
	onChronicError   func(camName string, errorCount int)
	onChronicRecover func(camName string)
	chronicReported  map[string]bool
	// onProtocolFallback fires when a camera is auto-promoted from TUTK
	// to WebRTC or demoted back from promoted WebRTC to TUTK.
	onProtocolFallback func(camName string, oldProtocol, newProtocol string, failStreak int)
	// onPowerChange fires when discovery reports a new Wyze cloud power
	// state for a camera.
	onPowerChange func(cam *Camera, power string)
	// resolver verifies TUTK cameras' LAN addresses before go2rtc dials
	// them; nil disables. onLanIPChange fires when a camera's effective
	// address changes, onLanStatus after every resolve. See lanip.go.
	resolver      LANResolver
	onLanIPChange func(cam *Camera, oldIP, newIP, source string)
	onLanStatus   func(cam *Camera)
	// pins are operator-pinned addresses by MAC; see pin.go.
	pins        map[string]string
	onPinChange func(pins map[string]string)
	// qualities are the operator's saved HD/SD choices by MAC; see
	// quality.go.
	qualities map[string]string
	// lightStreams are the cameras with a <cam>_tutk light stream in
	// go2rtc; see light.go.
	lightMu         sync.Mutex
	lightStreams    map[string]bool
	onQualityChange func(cam *Camera, quality string, saved map[string]string)
	// rules are the Settings page's runtime camera rules, excluded the
	// cameras they dropped at the last Discover; see rules.go.
	rules         *rulesState
	onRulesChange func(wyzeapi.CameraRules)
	localSubnets  func() ([]*net.IPNet, error)
	excluded      []Excluded
	// ignored is the operator's runtime ignore list keyed by MAC; see
	// ignore.go. onAdded / onRemoved fire when a camera enters or
	// leaves the registry so the WebUI, MQTT and recording can follow.
	ignored        map[string]wyzeapi.IgnoredCamera
	onIgnoreChange func(list []wyzeapi.IgnoredCamera)
	onAdded        func(cam *Camera)
	onRemoved      func(cam *Camera, reason string)
	// onVideoChange / onStreamError report whether frames are really
	// flowing and what go2rtc complained about; see video.go.
	onVideoChange   func(cam *Camera, old, cur Video)
	onStreamError   func(cam *Camera, msg string)
	onStreamRestart func(cam *Camera, reason string)
}

// chronicErrorThreshold is the consecutive-error count at which a
// camera is considered "stuck" — beyond go2rtc's transient blip into
// a sustained problem worth surfacing to operators.
const chronicErrorThreshold = 10

// NewManager creates a new camera manager. The go2rtcAPI may be nil
// at construction time — call SetGo2RTCAPI once go2rtc is ready. In
// the interim, the Manager can still do Discover() (pure Wyze API)
// but operations needing go2rtc are gated.
func NewManager(
	cfg *config.Config,
	api *wyzeapi.Client,
	go2rtcAPI *go2rtcmgr.APIClient,
	log zerolog.Logger,
) *Manager {
	m := &Manager{
		log: log,
		cfg: cfg,
		api: api,
		filter: &Filter{
			Names:  cfg.FilterNames,
			Models: cfg.FilterModels,
			MACs:   cfg.FilterMACs,
			Block:  cfg.FilterBlocks,
		},
		cameras:         make(map[string]*Camera),
		chronicReported: make(map[string]bool),
		ignored:         make(map[string]wyzeapi.IgnoredCamera),
	}
	if go2rtcAPI != nil {
		m.go2rtc.Store(go2rtcAPI)
	}
	return m
}

// SetGo2RTCAPI attaches (or replaces) the go2rtc API client. Called by
// main() once the go2rtc subprocess is ready. Safe to call concurrently
// with ongoing Manager operations — callers that need go2rtc use
// m.go2rtcClient() and gracefully handle a nil return.
func (m *Manager) SetGo2RTCAPI(api *go2rtcmgr.APIClient) {
	m.go2rtc.Store(api)
}

// go2rtcClient returns the currently-attached go2rtc API client, or nil
// if none is attached yet. Callers must handle nil.
func (m *Manager) go2rtcClient() *go2rtcmgr.APIClient {
	return m.go2rtc.Load()
}

// OnPowerChange registers a callback for a camera whose Wyze cloud
// power state changes at discovery.
func (m *Manager) OnPowerChange(fn func(cam *Camera, power string)) {
	m.onPowerChange = fn
}

// OnStateChange registers a callback for camera state changes.
func (m *Manager) OnStateChange(fn StateChangeFunc) {
	m.onChange = fn
}

// OnChronicError registers callbacks for a camera crossing the
// chronic-error threshold and for the same camera later recovering.
// Either may be nil. Each event fires at most once per crossing.
func (m *Manager) OnChronicError(onErr func(camName string, errorCount int), onRecover func(camName string)) {
	m.onChronicError = onErr
	m.onChronicRecover = onRecover
}

// OnProtocolFallback registers a callback for a camera being
// auto-promoted between streaming protocols (currently only
// TUTK → WebRTC). Fires once per camera per process lifetime.
func (m *Manager) OnProtocolFallback(fn func(camName string, oldProtocol, newProtocol string, failStreak int)) {
	m.onProtocolFallback = fn
}

// Cameras returns a snapshot of all managed cameras, sorted by name
// so callers (WebUI grid, MQTT discovery, M3U8 emit, snapshot loop)
// get stable ordering across discovery refreshes.
func (m *Manager) Cameras() []*Camera {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]*Camera, 0, len(m.cameras))
	for _, cam := range m.cameras {
		result = append(result, cam)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Name() < result[j].Name()
	})
	return result
}

// GetCamera returns a camera by name.
func (m *Manager) GetCamera(name string) *Camera {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cameras[name]
}

// InjectCamera adds a camera directly (for testing).
func (m *Manager) InjectCamera(name string, cam *Camera) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cameras[name] = cam
}

// Discover fetches cameras from the Wyze API and adds them.
func (m *Manager) Discover(ctx context.Context) error {
	cameras, err := m.api.GetCameraList()
	if err != nil {
		return err
	}

	// Filter out unsupported and user-filtered cameras.
	// Gwell-protocol cameras only get into the registry when
	// GWELL_ENABLED=true; gwell-proxy (spawned from cmd/wyze-bridge)
	// owns their actual streaming via the /internal/wyze/* shim.
	// When the flag is off, we preserve the pre-4.0 "skip" behavior
	// so folks without GW_ cameras don't pay the subprocess cost.
	var supported []wyzeapi.CameraInfo
	for _, cam := range cameras {
		if cam.IsGwell() && !m.cfg.GwellEnabled {
			m.log.Debug().
				Str("cam", cam.Nickname).
				Str("model", cam.Model).
				Msg("skipping Gwell camera (GWELL_ENABLED=false)")
			continue
		}
		supported = append(supported, cam)
	}

	filtered, dropped := m.applyRules(m.dropIgnored(m.filter.Apply(supported)))

	m.log.Info().
		Int("discovered", len(cameras)).
		Int("supported", len(supported)).
		Int("filtered", len(filtered)).
		Int("excluded_by_rules", len(dropped)).
		Msg("camera discovery complete")

	m.mu.Lock()
	m.excluded = dropped

	// Track which existing cameras are still present
	seen := make(map[string]bool)
	var added []*Camera

	for _, info := range filtered {
		name := registryName(info)
		seen[name] = true

		if existing, ok := m.cameras[name]; ok {
			// Update info (IP may have changed)
			oldPower := existing.GetInfo().Power
			existing.UpdateInfo(info)
			if info.Power != "" && info.Power != oldPower && m.onPowerChange != nil {
				go m.onPowerChange(existing, info.Power)
			}
			m.log.Debug().Str("cam", name).Str("ip", info.LanIP).Msg("camera info updated")
		} else {
			// New camera
			cam := NewCamera(
				info,
				m.cfg.CamQuality(name),
				m.cfg.CamAudio(name),
				m.cfg.CamRecord(name),
			)
			m.applyPinLocked(cam)
			m.applyQualityLocked(cam)
			m.cameras[name] = cam
			added = append(added, cam)
			m.log.Info().
				Str("cam", name).
				Str("model", info.ModelName()).
				Str("ip", cam.GetInfo().LanIP).
				Msg("new camera added")
		}
	}

	renamed := m.reapRenameOrphans(ctx, filtered)
	excluded := m.dropExcludedLocked(ctx, dropped)

	// Mark cameras not in discovery as offline
	for name, cam := range m.cameras {
		if !seen[name] && cam.GetState() != StateOffline {
			m.changeState(cam, StateOffline)
			m.log.Warn().Str("cam", name).Msg("camera no longer in discovery, marking offline")
		}
	}

	m.mu.Unlock()

	// Observers run outside the lock: they enumerate Cameras().
	for _, cam := range renamed {
		if m.onRemoved != nil {
			m.onRemoved(cam, "renamed")
		}
	}
	for _, cam := range excluded {
		if m.onRemoved != nil {
			m.onRemoved(cam, "excluded")
		}
	}
	for _, cam := range added {
		if m.onAdded != nil {
			m.onAdded(cam)
		}
	}

	return nil
}

// ConnectAll attempts to connect all offline/errored cameras to go2rtc in parallel.
func (m *Manager) ConnectAll(ctx context.Context) {
	m.mu.RLock()
	var toConnect []*Camera
	for _, c := range m.cameras {
		state := c.GetState()
		if state == StateOffline || state == StateError {
			toConnect = append(toConnect, c)
		}
	}
	m.mu.RUnlock()

	if len(toConnect) == 0 {
		return
	}

	var wg sync.WaitGroup
	for _, cam := range toConnect {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(c *Camera) {
			defer wg.Done()
			m.connectCamera(ctx, c)
		}(cam)
	}
	wg.Wait()
}

// connectCamera registers a camera's stream with go2rtc via the HTTP
// API. The stream URL is picked by protocol:
//
//   - TUTK: wyze:// source — go2rtc dials the camera directly.
//   - WebRTC (GW_BE1 / GW_DBD / any Gwell model without a LAN IP):
//     webrtc:http://loopback/internal/wyze/webrtc/<cam>#format=wyze —
//     go2rtc's native handler fetches the Wyze KVS signaling URL from
//     our shim and dials Wyze's mars-webcsrv itself.
//   - Gwell P2P (OG, Window Cam): empty URL, a publish-only slot. The
//     gwell-proxy sidecar's ffmpeg RTSP PUBLISH lands on this slot.
func (m *Manager) connectCamera(ctx context.Context, cam *Camera) {
	m.changeState(cam, StateConnecting)

	go2rtc := m.go2rtcClient()
	if go2rtc == nil {
		m.log.Debug().Str("cam", cam.Name()).Msg("skipping connect — go2rtc API not yet attached")
		return
	}

	// Check where the camera actually is before it is dialed: go2rtc
	// dials TUTK cameras, and gwell-proxy reads a Gwell P2P camera's
	// address from the shim. WebRTC goes through Wyze's cloud.
	if _, protocol := m.streamSourceFor(cam); lanDialed(protocol) {
		m.resolveLanIP(ctx, cam)
	}

	m.registerStream(ctx, go2rtc, cam)
}

// registerStream is the go2rtc half of connectCamera: hand the stream
// source to go2rtc and move the camera to Streaming (or Error). Split
// out so the LAN IP recheck can re-register a camera whose address
// moved without re-running the resolver it just ran.
func (m *Manager) registerStream(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	streamURL, protocol := m.streamSourceFor(cam)
	snap := cam.Snapshot()

	m.log.Info().
		Str("cam", cam.Name()).
		Str("ip", snap.Info.LanIP).
		Str("model", snap.Info.ModelName()).
		Str("protocol", protocol).
		Str("quality", snap.Quality).
		Bool("audio", snap.AudioOn).
		Bool("record", snap.Record).
		Bool("dtls", snap.Info.DTLS).
		Msg("connecting camera to go2rtc")

	// No DeleteStream first: go2rtc's PUT builds a fresh stream and
	// swaps it into its table, so the old (dead) source pool is already
	// gone from the name. (The delete that used to sit here never
	// deleted anything, see DeleteStream, and go2rtc's DELETE handler
	// writes its table without the lock its readers take.)
	if err := go2rtc.AddStream(ctx, cam.Name(), streamURL); err != nil {
		backoff := cam.IncrementError()
		errors := cam.GetErrorCount()
		if go2rtcmgr.Unreachable(err) {
			// go2rtc is down, not the camera: no chronic report and no
			// strike toward the WebRTC fallback. Reregister puts the
			// stream back as soon as go2rtc is up again.
			m.log.Warn().Err(err).
				Str("cam", cam.Name()).
				Dur("backoff", backoff).
				Msg("go2rtc not reachable; stream not added")
			return
		}
		m.log.Error().Err(err).
			Str("cam", cam.Name()).
			Str("protocol", protocol).
			Dur("backoff", backoff).
			Int("errors", errors).
			Msg("failed to add stream to go2rtc")
		m.maybeReportChronic(cam.Name(), errors)
		m.recordTUTKFailure(cam, protocol)
		return
	}

	m.log.Info().
		Str("cam", cam.Name()).
		Str("protocol", protocol).
		Msg("camera connected successfully")
	m.addSubstream(ctx, go2rtc, cam)
	m.addLightStream(ctx, go2rtc, cam)
	m.changeState(cam, StateStreaming)
}

// substreamWanted says whether the config asks for a substream of name.
func (m *Manager) substreamWanted(name string) bool {
	return m.cfg.CamSubstreamWidth(name) > 0 || m.cfg.CamSubstream(name)
}

// substreamSource is the go2rtc source of cam's substream, or "" for
// none: the SUBSTREAM_WIDTH transcode, else with SUBSTREAM the SD
// channel of a TUTK camera, or a second WebRTC session that asks for
// no profile, which gives the camera's default (lowest) profile. A
// TUTK camera with one resolution has no SD channel.
func (m *Manager) substreamSource(cam *Camera) string {
	name := cam.Name()
	if width := m.cfg.CamSubstreamWidth(name); width > 0 {
		return go2rtcmgr.SubstreamSource(name, width)
	}
	if !m.cfg.CamSubstream(name) {
		return ""
	}
	switch _, protocol := m.streamSourceFor(cam); protocol {
	case "tutk":
		if cam.GetInfo().HasFixedResolution() {
			return ""
		}
		return cam.SubstreamURL()
	case "webrtc":
		return m.webrtcSource(cam.Name(), "")
	}
	return ""
}

// HasSubstream says whether camera name has a <name>_sub stream.
func (m *Manager) HasSubstream(name string) bool {
	cam := m.GetCamera(name)
	return cam != nil && m.substreamSource(cam) != ""
}

// addSubstream adds cam's substream when it has one. It removes one
// left from a protocol that had it, such as TUTK before the WebRTC
// fallback.
func (m *Manager) addSubstream(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	name := cam.Name()
	sub := name + go2rtcmgr.SubstreamSuffix
	src := m.substreamSource(cam)
	if src == "" {
		if m.substreamWanted(name) {
			_ = go2rtc.DeleteStream(ctx, sub)
			if cam.GetInfo().HasFixedResolution() {
				m.log.Info().Str("cam", name).Msg("camera has one resolution, no SD substream; SUBSTREAM_WIDTH makes a smaller one")
			}
		}
		return
	}
	if err := go2rtc.AddStream(ctx, sub, src); err != nil {
		m.log.Warn().Err(err).Str("cam", name).Str("stream", sub).Msg("failed to add substream to go2rtc")
	}
}

// deleteStreams removes name's go2rtc stream and its substream.
func (m *Manager) deleteStreams(ctx context.Context, go2rtc *go2rtcmgr.APIClient, name string) {
	_ = go2rtc.DeleteStream(ctx, name)
	if m.substreamWanted(name) {
		_ = go2rtc.DeleteStream(ctx, name+go2rtcmgr.SubstreamSuffix)
	}
	m.deleteLightStream(ctx, go2rtc, name)
}

// Reregister adds every camera's stream to go2rtc again, all at once.
// Streams the bridge adds at runtime live only in go2rtc's memory, so
// after go2rtc restarts they're gone; without this each camera would
// wait for the health poll to notice and its reconnect backoff to run
// out. Addresses haven't changed, so the LAN resolver isn't asked.
// Gwell slots come back from go2rtc.yaml and are left to gwell-proxy;
// only their substreams are added again.
func (m *Manager) Reregister(ctx context.Context) {
	go2rtc := m.go2rtcClient()
	if go2rtc == nil {
		return
	}
	m.mu.RLock()
	cams := make([]*Camera, 0, len(m.cameras))
	for _, c := range m.cameras {
		cams = append(cams, c)
	}
	m.mu.RUnlock()

	var wg sync.WaitGroup
	for _, cam := range cams {
		if _, protocol := m.streamSourceFor(cam); protocol == "gwell" {
			m.addSubstream(ctx, go2rtc, cam)
			continue
		}
		wg.Add(1)
		go func(c *Camera) {
			defer wg.Done()
			m.registerStream(ctx, go2rtc, c)
		}(cam)
	}
	wg.Wait()
	m.log.Info().Int("cameras", len(cams)).Msg("streams re-added after go2rtc restart")
}

// streamSourceFor returns the go2rtc source URL and a label for the
// streaming protocol. Empty URL means publish-only slot (Gwell OG
// cameras receiving an RTSP PUSH from gwell-proxy).
func (m *Manager) streamSourceFor(cam *Camera) (url, protocol string) {
	name, url, protocol := cam.streamRoute()
	if protocol == "webrtc" {
		url = m.webrtcSource(name, m.cfg.CamWebRTCProfile(name))
	}
	return url, protocol
}

// webrtcSource is cam's go2rtc #format=wyze source. go2rtc sends a
// profile other than "" or "none" to the camera over the KVS data
// channel.
func (m *Manager) webrtcSource(name, profile string) string {
	src := fmt.Sprintf("webrtc:http://127.0.0.1:%d/internal/wyze/webrtc/%s#format=wyze", m.cfg.BridgePort, name)
	if profile != "" && profile != "none" {
		src += "#profile=" + profile
	}
	return src
}

// HealthCheck polls go2rtc for stream status and reconnects dead streams.
func (m *Manager) HealthCheck(ctx context.Context) {
	go2rtc := m.go2rtcClient()
	if go2rtc == nil {
		return
	}
	streams, err := go2rtc.ListStreams(ctx)
	if err != nil {
		m.log.Warn().Err(err).Msg("health check: failed to list streams")
		return
	}

	// Learn which streams re-serve a camera's stream before anything
	// is attributed, so a failed dial go2rtc reports against a copy
	// reaches the camera behind it.
	m.noteCopyStreams(streams)

	m.mu.RLock()
	cams := make([]*Camera, 0, len(m.cameras))
	for _, c := range m.cameras {
		cams = append(cams, c)
	}
	m.mu.RUnlock()

	now := time.Now()
	for _, cam := range cams {
		if cam.GetState() != StateStreaming {
			continue
		}

		// Gwell P2P cameras are fed by the gwell-proxy subprocess which
		// already has a deadman timer (no-data timeout) on its own
		// ffmpeg publisher. The go2rtc-side producer count is legitimately
		// zero during the 5-6 second window between our pre-registered
		// empty-src AddStream and the proxy's P2P handshake finishing.
		// Health-checking on go2rtc's Producers list would flap the
		// camera to Offline during that window, which triggers a reconnect
		// that re-PUTs the stream slot and kicks the in-flight publish —
		// the exact dance that caused gwell-proxy's ffmpeg to die with
		// av_interleaved_write_frame(): Broken pipe during bring-up.
		// The doorbells are Gwell too but stream over WebRTC through
		// go2rtc like everything else, so they are polled like
		// everything else; streamSourceFor is what decides.
		// Video status is still tracked, so the dashboard shows live
		// video and clears an error go2rtc reported before the publish.
		if _, protocol := m.streamSourceFor(cam); protocol == "gwell" {
			m.observeVideo(cam, streams[cam.Name()], now, false)
			continue
		}

		info, ok := streams[cam.Name()]
		if !ok || len(info.Producers) == 0 {
			// Route through StateError with backoff so reconnectErrored's
			// 10s ticker picks it up. Marking StateOffline used to leave
			// the camera stuck until the next Discover refresh — reconnect
			// only handles StateError, not StateOffline.
			oldState := cam.GetState()
			backoff := cam.IncrementError()
			m.log.Warn().
				Str("cam", cam.Name()).
				Dur("backoff", backoff).
				Msg("stream lost, will retry")
			if m.onChange != nil && oldState != StateError {
				m.onChange(cam, oldState, StateError)
			}
			m.maybeReportChronic(cam.Name(), cam.GetErrorCount())
			// A stream that reached Streaming and then went 0-producers
			// is a TUTK-path failure signal for HL_CAM4-class regressions
			// where TUTK dial appears to succeed but the P2P session
			// never delivers frames. The current-protocol lookup is
			// per-call (streamSourceFor is idempotent).
			_, protocol := m.streamSourceFor(cam)
			m.recordTUTKFailure(cam, protocol)
			continue
		}
		m.observeVideo(cam, info, now, true)
	}
}

// RunDiscoveryLoop runs the discovery + connect + health check loop.
func (m *Manager) RunDiscoveryLoop(ctx context.Context) {
	// Initial discovery
	if err := m.Discover(ctx); err != nil {
		m.log.Error().Err(err).Msg("initial discovery failed")
	}
	m.ConnectAll(ctx)

	refreshTicker := time.NewTicker(m.cfg.RefreshInterval)
	defer refreshTicker.Stop()

	healthTicker := time.NewTicker(30 * time.Second)
	defer healthTicker.Stop()

	reconnectTicker := time.NewTicker(10 * time.Second)
	defer reconnectTicker.Stop()

	// LAN IP recheck is optional (LAN_IP_RECHECK=0 disables); a nil
	// channel never fires in the select below. The first recheck comes
	// early: at startup every camera is probed at once, right after the
	// previous bridge let go of them, and a few Wi-Fi cameras miss that
	// first probe. Twenty seconds later they answer.
	var recheckC, firstRecheckC <-chan time.Time
	if m.cfg.LanIPRecheck > 0 {
		recheckTicker := time.NewTicker(m.cfg.LanIPRecheck)
		defer recheckTicker.Stop()
		recheckC = recheckTicker.C
		if first := min(firstLanRecheck, m.cfg.LanIPRecheck); first < m.cfg.LanIPRecheck {
			firstRecheck := time.NewTimer(first)
			defer firstRecheck.Stop()
			firstRecheckC = firstRecheck.C
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-refreshTicker.C:
			if err := m.Discover(ctx); err != nil {
				m.log.Error().Err(err).Msg("discovery refresh failed")
			}
			m.ConnectAll(ctx)
		case <-healthTicker.C:
			m.HealthCheck(ctx)
		case <-reconnectTicker.C:
			m.reconnectErrored(ctx)
		case <-firstRecheckC:
			firstRecheckC = nil
			m.RecheckLanIPs(ctx)
		case <-recheckC:
			m.RecheckLanIPs(ctx)
		}
	}
}

// firstLanRecheck is how soon after startup the first LAN IP recheck
// runs, ahead of the regular LAN_IP_RECHECK cadence.
const firstLanRecheck = 20 * time.Second

// registryName is the key a discovered camera gets in m.cameras: the
// Name discovery assigned, which wyzeapi.DisambiguateNames has already
// made unique across the account. Infos built without one (tests,
// older callers) fall back to the plain normalized nickname.
func registryName(info wyzeapi.CameraInfo) string {
	if info.Name != "" {
		return info.Name
	}
	return info.NormalizedName()
}

// reapRenameOrphans removes m.cameras entries whose MAC matches a
// just-discovered camera under a different normalized name (i.e. the
// user renamed the camera in the Wyze app). Without this, the old
// entry's go2rtc stream lingers forever — Discover only ever adds
// new entries, and the old name stays "offline" while a fresh entry
// is created under the new name. Called under m.mu.Lock() by Discover;
// returns the dropped cameras so Discover can notify observers once
// the lock is released.
func (m *Manager) reapRenameOrphans(ctx context.Context, filtered []wyzeapi.CameraInfo) []*Camera {
	var removed []*Camera
	newByMAC := make(map[string]string, len(filtered))
	for _, info := range filtered {
		if info.MAC == "" {
			continue
		}
		newByMAC[info.MAC] = registryName(info)
	}
	for oldName, existing := range m.cameras {
		info := existing.GetInfo()
		if info.MAC == "" {
			continue
		}
		newName, ok := newByMAC[info.MAC]
		if !ok || newName == oldName {
			continue
		}
		m.log.Info().
			Str("old_name", oldName).
			Str("new_name", newName).
			Str("mac", info.MAC).
			Msg("camera rename detected, dropping orphan entry")
		if go2rtc := m.go2rtcClient(); go2rtc != nil {
			m.deleteStreams(ctx, go2rtc, oldName)
		}
		delete(m.cameras, oldName)
		removed = append(removed, existing)
	}
	return removed
}

// reconnectErrored tries to reconnect cameras in error state whose backoff has elapsed.
func (m *Manager) reconnectErrored(ctx context.Context) {
	m.mu.RLock()
	var ready []*Camera
	for _, c := range m.cameras {
		if c.GetState() == StateError {
			c.mu.RLock()
			backoff := c.BackoffDuration()
			elapsed := time.Since(c.LastSeen)
			c.mu.RUnlock()
			if elapsed >= backoff {
				ready = append(ready, c)
			}
		}
	}
	m.mu.RUnlock()

	if len(ready) == 0 {
		return
	}

	var wg sync.WaitGroup
	for _, cam := range ready {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(c *Camera) {
			defer wg.Done()
			m.connectCamera(ctx, c)
		}(cam)
	}
	wg.Wait()
}

// RestartStream forces a camera reconnect. Replaces the stream in
// go2rtc via PUT (skipping DeleteStream to avoid go2rtc's unlocked
// DELETE map race; see registerStream) and notifies OnStreamRestart
// listeners so active player sockets reconnect to the new stream.
func (m *Manager) RestartStream(ctx context.Context, name string) {
	cam := m.GetCamera(name)
	if cam == nil {
		return
	}

	m.changeState(cam, StateOffline)
	m.connectCamera(ctx, cam)
	if cam.GetState() == StateStreaming && m.onStreamRestart != nil {
		m.onStreamRestart(cam, "manual restart")
	}
}

// StartStream ensures a camera stream is active.
func (m *Manager) StartStream(ctx context.Context, name string) {
	cam := m.GetCamera(name)
	if cam == nil {
		return
	}
	if cam.GetState() == StateStreaming {
		return
	}
	m.changeState(cam, StateOffline)
	m.connectCamera(ctx, cam)
}

// StopStream removes a stream from go2rtc and marks the camera offline.
func (m *Manager) StopStream(ctx context.Context, name string) {
	cam := m.GetCamera(name)
	if cam == nil {
		return
	}
	if go2rtc := m.go2rtcClient(); go2rtc != nil {
		m.deleteStreams(ctx, go2rtc, name)
	}
	m.changeState(cam, StateOffline)
}

func (m *Manager) changeState(cam *Camera, newState State) {
	oldState := cam.GetState()
	if oldState == newState {
		return
	}
	cam.SetState(newState)
	m.log.Debug().
		Str("cam", cam.Name()).
		Str("from", oldState.String()).
		Str("to", newState.String()).
		Msg("state change")

	if newState == StateStreaming {
		m.clearChronic(cam.Name())
	}

	if m.onChange != nil {
		m.onChange(cam, oldState, newState)
	}
}

// maybeReportChronic fires onChronicError the first time errorCount
// crosses chronicErrorThreshold for this camera.
func (m *Manager) maybeReportChronic(camName string, errorCount int) {
	if errorCount < chronicErrorThreshold {
		return
	}
	m.mu.Lock()
	already := m.chronicReported[camName]
	if !already {
		m.chronicReported[camName] = true
	}
	m.mu.Unlock()
	if already || m.onChronicError == nil {
		return
	}
	m.onChronicError(camName, errorCount)
}

// promotedWebRTCDemoteThreshold is how many consecutive real WebRTC
// failures a runtime-promoted camera tolerates (without ever having
// delivered live video since promotion) before demoting back to TUTK.
// Giving it 2 attempts covers a transient KVS signaling blip while
// ensuring a wedged or TUTK-only camera isn't trapped on WebRTC until
// the next process restart.
const promotedWebRTCDemoteThreshold = 2

// recordTUTKFailure bumps the camera's TUTK-fail streak and, if the
// configured threshold is met, flips the camera to the WebRTC path.
// Returns true if this call promoted the camera. Only counts when we're
// currently attempting the TUTK protocol — WebRTC / Gwell paths and
// already-promoted cameras are skipped. Wyze's 2025-02 firmware
// disabled TUTK on newer HL_CAM4 units without disabling the
// mars-webcsrv KVS path, so promotion recovers those cameras without
// operator intervention.
func (m *Manager) recordTUTKFailure(cam *Camera, protocol string) bool {
	return m.recordTUTKFailureAt(cam, protocol, time.Now())
}

func (m *Manager) recordTUTKFailureAt(cam *Camera, protocol string, now time.Time) bool {
	if protocol != "tutk" {
		return false
	}
	threshold := m.cfg.TUTKFallbackThreshold
	if threshold <= 0 {
		return false // operator disabled auto-fallback
	}
	if cam.ForceWebRTC() {
		return false // already promoted
	}
	streak := cam.IncrementTUTKFail()
	if streak < threshold {
		return false
	}
	// Cross-check: only promote if the model can plausibly stream
	// via WebRTC. The shim will call /v4/camera/get_streams which
	// only returns a KVS URL for cameras Wyze configured for WebRTC;
	// blindly flipping a model that doesn't have WebRTC available
	// would just swap one failure mode for another. We approximate
	// this by allowing promotion for any camera Wyze exposes MAC +
	// Model on — if promoted WebRTC also fails to deliver video,
	// recordPromotedWebRTCFailureAt demotes the camera back to TUTK.
	if !cam.setForceWebRTCAt(true, now) {
		return false
	}
	cam.ResetTUTKFail()
	m.log.Warn().
		Str("cam", cam.Name()).
		Str("model", cam.GetInfo().Model).
		Int("streak", streak).
		Msg("TUTK failing repeatedly, promoting camera to WebRTC")
	if m.onProtocolFallback != nil {
		m.onProtocolFallback(cam.Name(), "tutk", "webrtc", streak)
	}
	return true
}

// recordPromotedWebRTCFailureAt tracks real failures on a camera that
// was runtime-promoted from TUTK to WebRTC (never natively WebRTC).
// If promoted WebRTC has never delivered live video since promotion and
// fails promotedWebRTCDemoteThreshold times, the camera is demoted back
// to TUTK so a temporarily wedged or TUTK-only camera isn't trapped on
// WebRTC until a process restart. Once WebRTC delivers even one live
// video poll after promotion, the camera stays on WebRTC.
func (m *Manager) recordPromotedWebRTCFailureAt(cam *Camera, protocol string, now time.Time) bool {
	if protocol != "webrtc" {
		return false
	}
	info := cam.GetInfo()
	if info.IsWebRTCStreamer() {
		return false // natively WebRTC (registry or MODEL_OVERRIDES)
	}

	cam.mu.Lock()
	if !cam.forceWebRTC {
		cam.mu.Unlock()
		return false
	}
	if !cam.protocolChangedAt.IsZero() && cam.lastVideo.After(cam.protocolChangedAt) {
		cam.mu.Unlock()
		return false // promoted WebRTC already proved it works
	}
	cam.promotedWebRTCFailStreak++
	streak := cam.promotedWebRTCFailStreak
	if streak < promotedWebRTCDemoteThreshold {
		cam.mu.Unlock()
		return false
	}
	cam.forceWebRTC = false
	cam.protocolChangedAt = now
	cam.tutkFailStreak = 0
	cam.promotedWebRTCFailStreak = 0
	cam.mu.Unlock()

	m.log.Warn().
		Str("cam", cam.Name()).
		Str("model", info.Model).
		Int("streak", streak).
		Msg("promoted WebRTC failed to deliver video, demoting camera back to TUTK")
	if m.onProtocolFallback != nil {
		m.onProtocolFallback(cam.Name(), "webrtc", "tutk", streak)
	}
	return true
}

// clearChronic fires onChronicRecover if the camera was previously
// reported as chronic.
func (m *Manager) clearChronic(camName string) {
	m.mu.Lock()
	had := m.chronicReported[camName]
	if had {
		delete(m.chronicReported, camName)
	}
	m.mu.Unlock()
	if !had || m.onChronicRecover == nil {
		return
	}
	m.onChronicRecover(camName)
}
