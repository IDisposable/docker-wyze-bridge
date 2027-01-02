package camera

import (
	"context"
	"fmt"
	"net"
	neturl "net/url"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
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
	qualities       map[string]string
	onQualityChange func(cam *Camera, quality string, saved map[string]string)
	// options are the saved options of the cameras by MAC; see options.go.
	// optionMu keeps the saves in order, also in the state file.
	optionMu       sync.Mutex
	options        map[string]map[string]string
	onOptionChange func(cam *Camera, option string, saved map[string]map[string]string)
	// stopped are the MACs of the cameras with a stop command; see
	// stopped.go.
	stopped         map[string]bool
	onStoppedChange func(macs []string)
	stoppedMu       sync.Mutex // orders the saves of the stopped cameras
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
	gwellReconnect  func(ctx context.Context, mac string) error
	gwellStop       func(ctx context.Context, mac string) error
	ptzInverter     *wyzectl.Inverter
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
	m.ptzInverter = wyzectl.NewInverter(m.PTZInvert)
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
	supported := m.supportedCameras(cameras)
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
			if power := existing.GetInfo().Power; power != "" && power != oldPower && m.onPowerChange != nil {
				safe.Go(safe.Name{"power change", name}, func() { m.onPowerChange(existing, power) })
			}
			m.log.Debug().Str("cam", name).Str("ip", info.LanIP).Msg("camera info updated")
		} else {
			// New camera
			m.applyOptionsLocked(name, info.MAC)
			cam := NewCamera(
				info,
				m.cfg.CamQuality(name),
				m.cfg.CamAudio(name),
				m.cfg.CamRecord(name),
			)
			if m.needsGwellProxy(info) {
				cam.SetForceWebRTC(true)
			}
			m.applyRTSP(cam)
			m.applyPinLocked(cam)
			m.applyQualityLocked(cam)
			m.applyStoppedLocked(cam)
			m.cameras[name] = cam
			added = append(added, cam)
			m.log.Info().
				Str("cam", name).
				Str("model", info.ModelName()).
				Str("ip", cam.GetInfo().LanIP).
				Msg("new camera added")
		}
	}

	renamed := m.reapRenameOrphans(filtered)
	excluded := m.dropExcludedLocked(dropped)

	// Mark cameras not in discovery as offline
	for name, cam := range m.cameras {
		if !seen[name] && cam.GetState() != StateOffline {
			m.changeState(cam, StateOffline)
			m.log.Warn().Str("cam", name).Msg("camera no longer in discovery, marking offline")
		}
	}

	m.mu.Unlock()

	// go2rtc calls run outside the lock.
	go2rtc := m.go2rtcClient()
	for _, cam := range append(append([]*Camera(nil), renamed...), excluded...) {
		m.removeStreams(ctx, go2rtc, cam)
	}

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
		c := cam
		safe.Go(safe.Name{"connect", c.Name()}, func() {
			defer wg.Done()
			m.connectCamera(ctx, c)
		})
	}
	wg.Wait()
}

// connectCamera registers a camera's stream with go2rtc via the HTTP
// API. The stream URL is picked by protocol:
//
//   - TUTK: wyze:// source — go2rtc dials the camera directly.
//   - RTSP (RTSP_URL_<CAM>): the camera's own RTSP server. Commands go
//     over <cam>_tutk.
//   - WebRTC (AN_RDB1, AN_RSCW, HL_BC, LD_CFP, and promoted cameras):
//     webrtc:http://loopback/internal/wyze/webrtc/<cam>#format=wyze —
//     go2rtc's native handler fetches the Wyze KVS signaling URL from
//     our shim and dials Wyze's mars-webcsrv itself.
//   - Lake (Pan v4, Bulb Cam Pan, Solar Cam Pan, Battery Video Doorbell):
//     webrtc:ws://loopback/internal/wyze/lake/<cam>#format=lake, where
//     our shim does the Agora signaling.
//   - Gwell P2P (the GW_ models): http://loopback/stream/<MAC>
//     on gwell-proxy, which serves the camera as MPEG-TS.
func (m *Manager) connectCamera(ctx context.Context, cam *Camera) {
	m.connect(ctx, cam, false)
}

// connect is connectCamera. restart skips the backoff of the LAN sweep and
// disconnects the viewers.
func (m *Manager) connect(ctx context.Context, cam *Camera, restart bool) {
	if cam.streams.stopped.Load() {
		return
	}

	// Without go2rtc the state stays, so that ConnectAll takes the camera.
	go2rtc := m.go2rtcClient()
	if go2rtc == nil {
		m.log.Debug().Str("cam", cam.Name()).Msg("skipping connect: go2rtc API not yet attached")
		return
	}
	m.changeState(cam, StateConnecting)

	// Check where the camera actually is before it is dialed: go2rtc
	// dials TUTK cameras, and gwell-proxy reads a Gwell P2P camera's
	// address from the shim. WebRTC goes through Wyze's cloud.
	if _, protocol := m.streamSourceFor(cam); lanDialed(protocol) {
		m.resolveLan(ctx, cam, restart)
	}

	if restart {
		m.replaceStream(ctx, go2rtc, cam)
		return
	}
	m.registerStream(ctx, go2rtc, cam)
}

// Reregister adds every camera's stream to go2rtc again, all at once.
// Streams the bridge adds at runtime live only in go2rtc's memory, so
// after go2rtc restarts they're gone; without this each camera would
// wait for the health poll to notice and its reconnect backoff to run
// out. Addresses haven't changed, so the LAN resolver isn't asked.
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
		wg.Add(1)
		c := cam
		safe.Go(safe.Name{"register", c.Name()}, func() {
			defer wg.Done()
			m.registerStream(ctx, go2rtc, c)
		})
	}
	wg.Wait()
	m.log.Info().Int("cameras", len(cams)).Msg("streams re-added after go2rtc restart")
}

// streamSourceFor returns the go2rtc source URL and a label for the
// streaming protocol.
func (m *Manager) streamSourceFor(cam *Camera) (url, protocol string) {
	name, url, protocol := cam.streamRoute()
	switch protocol {
	case "lake":
		url = withLinger(m.lakeSource(name), m.cfg.LakeLinger)
	case "webrtc":
		url = withLinger(m.webrtcSource(name, m.webrtcProfile(cam)), m.cfg.StreamLinger)
	case "tutk", "rtsp":
		url = withLinger(url, m.cfg.StreamLinger)
		if !cam.GetInfo().HasBattery() {
			url += stallParam
		}
	case "gwell":
		url = m.gwellSource(cam.GetInfo().MAC, cam.GetAudioOn())
	}
	return url, protocol
}

// stallParam makes go2rtc connect again when a viewer waits for video and
// none comes for 20 s, for a camera that goes on with the sound. The
// viewers stay connected. restartIfFrozen is for the other routes, and for
// a camera that this does not repair.
const stallParam = "#stall=20"

// withLinger makes go2rtc keep src open for d after its last viewer, so a
// move from the dashboard to a camera page does not dial again. Only
// IDisposable/go2rtc has #linger, in seconds. The _sub and _tutk streams
// do not linger: each is a second session to the camera.
func withLinger(src string, d time.Duration) string {
	if seconds := int(d / time.Second); seconds > 0 {
		return fmt.Sprintf("%s#linger=%d", src, seconds)
	}
	return src
}

// lakeSource is the go2rtc source of a Lake camera: the signaling shim,
// whose websocket stays open as long as the stream.
func (m *Manager) lakeSource(name string) string {
	return fmt.Sprintf("webrtc:ws://127.0.0.1:%d/internal/wyze/lake/%s#format=lake", m.cfg.BridgePort, name)
}

// gwellSource is the go2rtc source of a Gwell P2P camera: gwell-proxy's
// MPEG-TS stream.
func (m *Manager) gwellSource(mac string, audio bool) string {
	src := fmt.Sprintf("http://127.0.0.1:%d/stream/%s", m.cfg.GwellProxyPort(), neturl.PathEscape(mac))
	if !audio {
		src += "?audio=false"
	}
	return src
}

// webrtcProfile is the profile go2rtc asks cam for: WEBRTC_PROFILE, else
// at quality hd the model's HDProfile.
func (m *Manager) webrtcProfile(cam *Camera) string {
	if p := m.cfg.CamWebRTCProfile(cam.Name()); p != "" {
		return p
	}
	if cam.GetQuality() == "hd" {
		return cam.GetInfo().HDProfile()
	}
	return ""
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
			m.recordRouteFailure(cam, protocol)
			continue
		}
		m.observeVideo(cam, info, now, true)
		m.noteDialError(ctx, cam, info)
	}
}

// RunDiscoveryLoop runs the discovery + connect + health check loop.
func (m *Manager) RunDiscoveryLoop(ctx context.Context) {
	// Initial discovery
	var retryC <-chan time.Time
	if err := m.Discover(ctx); err != nil {
		m.log.Error().Err(err).Msg("initial discovery failed")
		retryC = time.After(discoveryRetryWait(err))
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
			retryC = nil
			if err := m.Discover(ctx); err != nil {
				m.log.Error().Err(err).Msg("discovery refresh failed")
				retryC = time.After(discoveryRetryWait(err))
			}
			m.ConnectAll(ctx)
		case <-retryC:
			retryC = nil
			if err := m.Discover(ctx); err != nil {
				m.log.Warn().Err(err).Msg("discovery retry failed")
				retryC = time.After(discoveryRetryWait(err))
				continue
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

// discoveryRetry is the wait after a failed discovery, so a short Wyze
// failure does not cost a full REFRESH_INTERVAL.
const discoveryRetry = time.Minute

// discoveryRetryWait is the wait before discovery runs again after err:
// discoveryRetry, or longer when Wyze or a paused login asks for it.
func discoveryRetryWait(err error) time.Duration {
	return max(discoveryRetry, wyzeapi.BackoffWait(err))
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
// returns the dropped cameras so Discover can remove their go2rtc
// streams and notify observers once the lock is released.
func (m *Manager) reapRenameOrphans(filtered []wyzeapi.CameraInfo) []*Camera {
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
		c := cam
		safe.Go(safe.Name{"connect", c.Name()}, func() {
			defer wg.Done()
			m.connectCamera(ctx, c)
		})
	}
	wg.Wait()
}

// SetGwellReconnect attaches the call that ends gwell-proxy's wait
// between two connects of the camera with this MAC.
func (m *Manager) SetGwellReconnect(fn func(ctx context.Context, mac string) error) {
	m.gwellReconnect = fn
}

// SetGwellStop attaches the call that ends the P2P session of the camera with
// this MAC. Without it gwell-proxy lingers.
func (m *Manager) SetGwellStop(fn func(ctx context.Context, mac string) error) {
	m.gwellStop = fn
}

// RestartStream forces a camera reconnect now: it starts every retry
// wait of the camera from the beginning. Replaces the stream in go2rtc,
// disconnects its viewers, and notifies OnStreamRestart listeners so
// players that wait on a dial connect to the new stream.
func (m *Manager) RestartStream(ctx context.Context, name string) {
	cam := m.GetCamera(name)
	if cam == nil {
		return
	}

	m.startStreams(cam)
	m.saveStopped(cam)
	cam.resetRetry(time.Now())
	m.retryRTSP(cam, time.Now())
	m.changeState(cam, StateOffline)
	m.connect(ctx, cam, true)
	if _, protocol := m.streamSourceFor(cam); protocol == "gwell" && m.gwellReconnect != nil {
		if err := m.gwellReconnect(ctx, cam.GetInfo().MAC); err != nil {
			m.log.Debug().Err(err).Str("cam", cam.Name()).Msg("gwell-proxy reconnect failed")
		}
	}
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
	m.startStreams(cam)
	m.saveStopped(cam)
	if cam.GetState() == StateStreaming {
		return
	}
	m.changeState(cam, StateOffline)
	m.connectCamera(ctx, cam)
}

// StopStream removes a stream from go2rtc and marks the camera offline until
// a start, also across a restart of the bridge.
func (m *Manager) StopStream(ctx context.Context, name string) {
	cam := m.GetCamera(name)
	if cam == nil {
		return
	}
	m.stopStreams(ctx, m.go2rtcClient(), cam, true)
	m.saveStopped(cam)
}

// PowerOffStream is StopStream for a camera that was powered off. This stop
// ends with the bridge: the user can power the camera on in the Wyze app,
// and the bridge does not see that as a start.
func (m *Manager) PowerOffStream(ctx context.Context, name string) {
	if cam := m.GetCamera(name); cam != nil {
		m.stopStreams(ctx, m.go2rtcClient(), cam, false)
	}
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
// delivered live video since promotion) before demoting back to its own
// route. Giving it 2 attempts covers a transient KVS signaling blip while
// ensuring a wedged camera, or one with no WebRTC, isn't trapped on
// WebRTC until the next process restart.
const promotedWebRTCDemoteThreshold = 2

// supportedCameras drops the cameras that have no route. Without
// gwell-proxy (GWELL_ENABLED=false) a Gwell camera has only WebRTC.
func (m *Manager) supportedCameras(cameras []wyzeapi.CameraInfo) []wyzeapi.CameraInfo {
	var out []wyzeapi.CameraInfo
	for _, cam := range cameras {
		if m.needsGwellProxy(cam) && !cam.HasWebRTCRoute() {
			m.log.Debug().
				Str("cam", cam.Nickname).
				Str("model", cam.Model).
				Msg("skipping Gwell camera (GWELL_ENABLED=false)")
			continue
		}
		out = append(out, cam)
	}
	return out
}

// needsGwellProxy says whether the camera streams through gwell-proxy
// and GWELL_ENABLED=false turned that off.
func (m *Manager) needsGwellProxy(info wyzeapi.CameraInfo) bool {
	return !m.cfg.GwellEnabled && info.IsGwell() && !info.IsWebRTCStreamer()
}

// recordRouteFailure bumps the camera's fail streak on its own route
// (TUTK or Gwell) and, if the configured threshold is met, flips the
// camera to the WebRTC path. Returns true if this call promoted the
// camera. WebRTC and Lake cameras, already-promoted cameras and models
// with no WebRTC route are skipped. It recovers an HL_CAM4 whose firmware
// has no TUTK, and a Gwell camera that the bridge cannot reach on the LAN.
// A port sweep that found nothing is enough by itself: go2rtc tried the LAN,
// the TUTK servers and each port, and does not sweep again for 10 minutes.
func (m *Manager) recordRouteFailure(cam *Camera, protocol string) bool {
	return m.recordRouteFailureAt(cam, protocol, time.Now())
}

func (m *Manager) recordRouteFailureAt(cam *Camera, protocol string, now time.Time) bool {
	if protocol == "rtsp" {
		return m.recordRTSPFailure(cam, now, m.cfg.TUTKFallbackThreshold)
	}
	if protocol != "tutk" && protocol != "gwell" {
		return false
	}
	threshold := m.cfg.TUTKFallbackThreshold
	if threshold <= 0 {
		return false // operator disabled auto-fallback
	}
	if cam.ForceWebRTC() {
		return false // already promoted
	}
	if !cam.GetInfo().HasWebRTCRoute() {
		return false
	}
	streak := cam.IncrementTUTKFail()
	if streak < threshold && !(protocol == "tutk" && cam.sweepFailed()) {
		return false
	}
	// A model not flagged NoWebRTC may still have no KVS URL from
	// /v4/camera/get_streams. If promoted WebRTC delivers no video,
	// recordPromotedWebRTCFailureAt demotes the camera back.
	if !cam.setForceWebRTCAt(true, now) {
		return false
	}
	cam.ResetTUTKFail()
	m.log.Warn().
		Str("cam", cam.Name()).
		Str("model", cam.GetInfo().Model).
		Str("protocol", protocol).
		Int("streak", streak).
		Msg("stream failing repeatedly, promoting camera to WebRTC")
	if m.onProtocolFallback != nil {
		m.onProtocolFallback(cam.Name(), protocol, "webrtc", streak)
	}
	return true
}

// recordPromotedWebRTCFailureAt tracks real failures on a camera that
// was runtime-promoted to WebRTC (never natively WebRTC).
// If promoted WebRTC has never delivered live video since promotion and
// fails promotedWebRTCDemoteThreshold times, the camera is demoted back
// to its own route so a temporarily wedged camera isn't trapped on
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
	if m.needsGwellProxy(info) {
		return false // no other route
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
	_, _, own := cam.streamRoute()

	m.log.Warn().
		Str("cam", cam.Name()).
		Str("model", info.Model).
		Int("streak", streak).
		Str("protocol", own).
		Msg("promoted WebRTC failed to deliver video, demoting camera back")
	if m.onProtocolFallback != nil {
		m.onProtocolFallback(cam.Name(), "webrtc", own, streak)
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
