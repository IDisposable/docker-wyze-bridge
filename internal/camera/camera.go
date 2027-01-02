// Package camera manages per-camera state machines and the camera lifecycle.
package camera

import (
	"net/url"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// State represents the current state of a camera.
type State int

const (
	StateOffline State = iota
	StateDiscovering
	StateConnecting
	StateStreaming
	StateError
)

// String returns the human-readable state name.
func (s State) String() string {
	switch s {
	case StateOffline:
		return "offline"
	case StateDiscovering:
		return "discovering"
	case StateConnecting:
		return "connecting"
	case StateStreaming:
		return "streaming"
	case StateError:
		return "error"
	default:
		return "unknown"
	}
}

// Camera represents a single managed camera with its state.
type Camera struct {
	Info        wyzeapi.CameraInfo
	State       State
	Quality     string
	AudioOn     bool
	Record      bool
	ConnectedAt time.Time
	LastSeen    time.Time
	ErrorCount  int
	// tutkFailStreak counts consecutive connect failures on the camera's
	// own route, TUTK or Gwell.
	// Reset on StateStreaming. Once it crosses the manager's threshold
	// the camera flips to forceWebRTC. See DOCS/TUTK_WEBRTC_FALLBACK_DESIGN.md.
	tutkFailStreak int
	// forceWebRTC overrides the model registry's routing default and
	// pins this camera to the WebRTC path. Set by the runtime
	// auto-fallback and cleared again if promoted WebRTC fails without
	// ever delivering video, and set for a Gwell camera when gwell-proxy
	// is off.
	forceWebRTC bool
	// cloudCard is set after the cloud reported the microSD card.
	cloudCard bool
	// rtspURL is the camera's own RTSP server (RTSP_URL_<CAM>), nil for
	// none. It wins over each other route; see usesRTSPLocked.
	rtspURL    *url.URL
	rtspFailed bool
	// protocolChangedAt records when forceWebRTC or rtspFailed last flipped
	// so pre-switch dial errors don't immediately tear down the new path
	// and so we know whether promoted WebRTC has ever delivered video.
	protocolChangedAt time.Time
	// promotedWebRTCFailStreak counts consecutive real WebRTC failures
	// after a runtime TUTK→WebRTC promotion before any live video has
	// arrived on WebRTC. Once it hits promotedWebRTCDemoteThreshold the
	// camera demotes back to TUTK.
	promotedWebRTCFailStreak int
	// lanIP overrides Info.LanIP once the LAN resolver has verified
	// the camera answers at a different address than the Wyze cloud
	// reports (the cloud lags DHCP changes by hours). Empty means the
	// cloud IP is believed. Survives UpdateInfo so a 30-minute refresh
	// can't put the stale address back; the resolver clears it when
	// the cloud catches up. See internal/lanresolve.
	lanIP string
	// powerReadAt is when a cloud state read last gave the power state
	// (ReadPower), the zero time for never.
	powerReadAt time.Time
	// pinnedIP is an operator-set address (detail page / state file)
	// that beats both the cloud's and the resolver's. For cameras the
	// resolver can't reach, e.g. on a VLAN ARP doesn't cross.
	pinnedIP string
	// How the resolver last did with this camera, for the detail page
	// and /api/cameras: lanSource is the rung that verified the current
	// address ("" until one has), lanVerifiedAt when it last verified
	// (resolve or recheck), lanMisses how many LAN sweeps in a row
	// failed to hear the camera's MAC (0 while it verifies).
	lanSource     string
	lanVerifiedAt time.Time
	lanMisses     int
	// audioCodec is go2rtc's name for the sound of the last connection, and
	// audioKnown says that there was one.
	audioCodec string
	audioKnown bool
	// pullers counts browsers holding a /ws proxy socket for this
	// camera's stream. go2rtc doesn't list a consumer it couldn't feed,
	// so without this a dashboard waiting on a dead camera would read
	// as "idle" instead of "no video". See video.go.
	pullers int
	// pulledAt is when the last of them connected.
	pulledAt time.Time
	// Video flow bookkeeping; see video.go. video/lastBytes/stalledPolls
	// are poll-to-poll state reset whenever the camera leaves
	// StateStreaming. lastVideo, lastError and lastErrorAt are history.
	// stuckPolls counts health polls running with someone pulling and
	// no video track; videoFailStreak counts restarts that didn't bring
	// video back and widens the gap before the next. Both clear the
	// moment video flows. See retryIfStalled.
	video            Video
	lastVideo        time.Time
	lastBytes        int
	stalledPolls     int
	stuckPolls       int
	videoFailStreak  int
	lastError        string
	lastErrorAt      time.Time
	lastErrorRecheck time.Time
	// gwellError is why gwell-proxy got no video. go2rtc sees only a stream
	// with no video, and its own error drives the retries, so this one is
	// apart. See shownError.
	gwellError   string
	gwellErrorAt time.Time
	// dialFailures counts the dials go2rtc reported failing since
	// video last flowed (recordError). Kept apart from ErrorCount,
	// which drives the reconnect backoff and the chronic report for
	// the bridge's own failed connects; a camera that timed out a few
	// dials shouldn't wait five minutes to come back after a go2rtc
	// blip. The two are added up as error_count for the outside.
	dialFailures int
	lastRestart  time.Time // last stream restart by the health poll; see video.go
	mu           sync.RWMutex
	// streams orders the camera's go2rtc calls; see streams.go.
	streams streamSet
}

// NewCamera creates a new Camera from discovered info with default settings.
func NewCamera(info wyzeapi.CameraInfo, quality string, audio, record bool) *Camera {
	return &Camera{
		Info:    info,
		State:   StateOffline,
		Quality: quality,
		AudioOn: audio,
		Record:  record,
	}
}

// GetState returns the current state (thread-safe).
func (c *Camera) GetState() State {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.State
}

// SetState updates the camera state (thread-safe).
func (c *Camera) SetState(s State) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.State = s
	if s == StateStreaming {
		c.ConnectedAt = time.Now()
		c.ErrorCount = 0
		c.tutkFailStreak = 0
		c.promotedWebRTCFailStreak = 0
	} else {
		c.resetFlow()
	}
	c.LastSeen = time.Now()
}

// IncrementError increments the error count and returns the new backoff duration.
func (c *Camera) IncrementError() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ErrorCount++
	c.State = StateError
	c.resetFlow()
	return c.BackoffDuration()
}

// IncrementTUTKFail bumps the TUTK-path failure streak and returns
// the new count. Reset via SetState(StateStreaming) or ResetTUTKFail.
func (c *Camera) IncrementTUTKFail() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tutkFailStreak++
	return c.tutkFailStreak
}

// TUTKFailStreak returns the current consecutive-TUTK-failure count.
func (c *Camera) TUTKFailStreak() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.tutkFailStreak
}

// ResetTUTKFail clears the TUTK-failure streak without changing state.
// Called when the routing decision no longer involves TUTK (e.g. after
// promotion to WebRTC) so a later demotion starts from zero.
func (c *Camera) ResetTUTKFail() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tutkFailStreak = 0
}

// ForceWebRTC returns true when this camera has been runtime-promoted
// past the model registry's default routing.
func (c *Camera) ForceWebRTC() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.forceWebRTC
}

// UsesTUTK reports whether the camera takes TUTK commands, accounting for
// runtime fallback to WebRTC. With UsesRTSP only the commands go over TUTK;
// see Manager.ControlStream.
func (c *Camera) UsesTUTK() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return !c.forceWebRTC && c.Info.IsTutkStreamer()
}

// UsesWebRTC reports whether the camera defaults to WebRTC or has fallen back to it.
func (c *Camera) UsesWebRTC() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.usesWebRTCLocked()
}

func (c *Camera) usesWebRTCLocked() bool {
	return c.forceWebRTC || c.Info.IsWebRTCStreamer()
}

// streamRoute captures the camera name, protocol, and any TUTK source URL
// under one lock so the routing decision and URL use the same camera state.
func (c *Camera) streamRoute() (name, url, protocol string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	name = c.Info.Name
	switch {
	case c.usesRTSPLocked():
		return name, rtspSource(c.rtspURL, c.Quality), "rtsp"
	case c.Info.IsLakeStreamer():
		return name, "", "lake"
	case c.usesWebRTCLocked():
		return name, "", "webrtc"
	case c.Info.IsGwell():
		return name, "", "gwell"
	default:
		return name, c.streamURLLocked(c.Quality), "tutk"
	}
}

// UsesGwell reports whether the video comes over Gwell P2P, so that the
// camera takes the commands of a Gwell video session.
func (c *Camera) UsesGwell() bool {
	_, _, protocol := c.streamRoute()
	return protocol == "gwell"
}

// SetForceWebRTC pins (or unpins) this camera to the WebRTC path.
// Idempotent; returns true when the flag actually changed.
func (c *Camera) SetForceWebRTC(on bool) bool {
	return c.setForceWebRTCAt(on, time.Now())
}

// setForceWebRTCAt updates forceWebRTC and stamps protocolChangedAt
// with the caller-supplied timestamp (used by health/retry logic so
// simulated clocks stay deterministic in tests).
func (c *Camera) setForceWebRTCAt(on bool, at time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.forceWebRTC == on {
		return false
	}
	c.forceWebRTC = on
	c.protocolChangedAt = at
	c.promotedWebRTCFailStreak = 0
	return true
}

// PromotedWebRTCFailStreak returns the consecutive failure count on a
// runtime-promoted WebRTC stream prior to first video.
func (c *Camera) PromotedWebRTCFailStreak() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.promotedWebRTCFailStreak
}

// BackoffDuration returns the current backoff duration based on error count.
// Formula: min(5s * 2^errorCount, 5min)
func (c *Camera) BackoffDuration() time.Duration {
	d := 5 * time.Second
	for i := 0; i < c.ErrorCount; i++ {
		d *= 2
		if d > 5*time.Minute {
			return 5 * time.Minute
		}
	}
	return d
}

// Name returns the normalized camera name. Safe without locking:
// Info.Name is assigned once at NewCamera time and never mutated —
// UpdateInfo keeps the old Name even when IP/firmware/nickname change.
func (c *Camera) Name() string {
	return c.Info.Name
}

// StreamURL returns the go2rtc wyze:// URL for this camera. Reads
// Info + Quality under the lock so it's consistent with concurrent
// UpdateInfo / SetQuality. Uses the resolved LAN IP when one is set.
func (c *Camera) StreamURL() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.streamURLLocked(c.Quality)
}

// SubstreamURL is StreamURL on the camera's SD channel.
func (c *Camera) SubstreamURL() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.streamURLLocked("sd")
}

// streamURLLocked is the wyze:// URL at quality. With audio off it asks
// go2rtc for no audio track. Caller holds c.mu.
func (c *Camera) streamURLLocked(quality string) string {
	u := c.info().StreamURL(quality)
	if !c.AudioOn {
		u += "&audio=false"
	}
	return u
}

// SetPower records the Wyze cloud power state after a power command.
func (c *Camera) SetPower(power string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Info.Power = power
}

// powerReadTTL is how long a power state from ReadPower wins over the one
// of the device list. The reads come every 5 minutes or more often.
const powerReadTTL = 15 * time.Minute

// ReadPower records the power state from a cloud state read. The device
// list has a different field for it, and the two can disagree.
func (c *Camera) ReadPower(power string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Info.Power = power
	c.powerReadAt = time.Now()
}

// SetBattery records the battery level in percent from a cloud state read.
func (c *Camera) SetBattery(percent int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Info.Battery = &percent
}

// SetHardware records what a cloud read said about the camera's hardware. A
// value that it does not have keeps the last one.
func (c *Camera) SetHardware(hw *wyzeapi.HardwareState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if hw.Charging != nil {
		c.Info.Charging = hw.Charging
	}
	if hw.Card != "" {
		c.cloudCard = true
		used := hw.CardUsedPercent()
		if hw.Card == "ready" && hw.CardTotal == nil {
			used = c.Info.SDCardUsed // from SetSessionCard
		}
		c.Info.SDCard, c.Info.SDCardUsed = hw.Card, used
	}
}

// SetSessionCard records the microSD card that the camera reported at the
// login of its TUTK session. It returns false when the report has no known
// state, or when the cloud, which is newer, has another state.
func (c *Camera) SetSessionCard(card wyzectl.Card) bool {
	state := card.State()
	c.mu.Lock()
	defer c.mu.Unlock()
	if state == "" || c.cloudCard && c.Info.SDCard != state {
		return false
	}
	c.Info.SDCard, c.Info.SDCardUsed = state, card.UsedPercent()
	return true
}

// UpdateInfo updates the camera info (e.g., after re-discovery with new IP).
func (c *Camera) UpdateInfo(info wyzeapi.CameraInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if info.Battery == nil {
		// The device list does not have the level of each camera.
		info.Battery = c.Info.Battery
	}
	// Only a hardware read and the TUTK login have these.
	info.Charging, info.SDCard, info.SDCardUsed = c.Info.Charging, c.Info.SDCard, c.Info.SDCardUsed
	if time.Since(c.powerReadAt) < powerReadTTL {
		info.Power = c.Info.Power
	}
	c.Info = info
}

// GetInfo returns a consistent snapshot of the Info struct. Use this
// instead of reading c.Info directly when concurrency matters — a
// bare c.Info read can tear against UpdateInfo's assignment. The
// LanIP field reflects the resolved address when one is set, so every
// consumer (stream URL, WebUI, MQTT, webhooks) agrees on where the
// camera is.
func (c *Camera) GetInfo() wyzeapi.CameraInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.info()
}

// info is GetInfo without the lock, for callers that already hold it.
// Address precedence: pinned by the operator, then resolver-verified,
// then whatever the cloud said.
func (c *Camera) info() wyzeapi.CameraInfo {
	info := c.Info
	switch {
	case c.pinnedIP != "":
		info.LanIP = c.pinnedIP
	case c.lanIP != "":
		info.LanIP = c.lanIP
	}
	return info
}

// PinnedIP returns the operator-pinned address, "" when none.
func (c *Camera) PinnedIP() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.pinnedIP
}

// fixedIP returns the address the operator set, on the detail page or in
// GWELL_LAN_IPS, or "" when there is none.
func (c *Camera) fixedIP() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.pinnedIP == "" && c.Info.LanIPFixed {
		return c.Info.LanIP
	}
	return c.pinnedIP
}

// SetPinnedIP pins (or with "" unpins) the camera's address. Returns
// true when the effective address — what GetInfo and StreamURL report
// — actually changed. The resolver's override is kept underneath so
// unpinning falls back to it, not to the cloud's possibly stale value.
func (c *Camera) SetPinnedIP(ip string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	before := c.info().LanIP
	c.pinnedIP = ip
	return c.info().LanIP != before
}

// LanIPs returns the address the Wyze cloud reports and the one the
// LAN resolver verified ("" when none, or when they agree).
func (c *Camera) LanIPs() (cloud, resolved string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Info.LanIP, c.lanIP
}

// SetLanIP records (or with "" clears) the resolver-verified address.
// A value equal to the cloud IP is stored as "" since there is nothing
// to override. Returns true when the effective address — what GetInfo
// and StreamURL report — actually changed.
func (c *Camera) SetLanIP(ip string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	before := c.info().LanIP
	if ip == c.Info.LanIP {
		ip = ""
	}
	c.lanIP = ip
	return c.info().LanIP != before
}

// lanAbsentAfter is how many LAN sweeps in a row have to miss a camera
// before the dashboard suggests it isn't on this LAN at all. One miss
// can be a camera rebooting; two full sweeps a few minutes apart with
// no answer means it's somewhere else (another house on the same Wyze
// account, typically).
const lanAbsentAfter = 2

// lanAbsent is the "probably not on this LAN" verdict; see
// lanAbsentAfter. A camera that verified on this LAN or sent video at
// any point in this run doesn't qualify: a Wi-Fi camera dozing in power
// save can miss a couple of sweeps and still be in the next room, and
// ARP can't hear a camera on another VLAN that streams fine.
func (c *Camera) lanAbsent() bool {
	return c.lanMisses >= lanAbsentAfter && c.lanVerifiedAt.IsZero() && c.lastVideo.IsZero()
}

// heardWithin reports whether the camera proved it was on the LAN (an
// ARP answer or video arriving) in the last d.
func (c *Camera) heardWithin(d time.Duration, now time.Time) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	last := c.lanVerifiedAt
	if c.lastVideo.After(last) {
		last = c.lastVideo
	}
	return !last.IsZero() && now.Sub(last) < d
}

// LanStatus returns the resolver's history for this camera: the rung
// that verified its address ("" if none ever has), when it last
// verified, and the sweeps in a row that failed to hear it.
func (c *Camera) LanStatus() (source string, verifiedAt time.Time, misses int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lanSource, c.lanVerifiedAt, c.lanMisses
}

// noteLanVerified records a successful verification by source, or by
// the periodic recheck when source is "" (the rung stays as it was,
// or becomes "recheck" if no rung ever verified the camera — the
// startup probe missed it and the recheck caught it).
func (c *Camera) noteLanVerified(source string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case source != "":
		c.lanSource = source
	case c.lanSource == "":
		c.lanSource = "recheck"
	}
	c.lanVerifiedAt = time.Now()
	c.lanMisses = 0
}

// noteLanMisses records that the resolver couldn't verify the camera
// and how many sweeps have now failed to find it. The source and
// verified-at history stay: "last verified 3h ago via sweep" is useful
// context for a camera that is missing now.
func (c *Camera) noteLanMisses(misses int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lanMisses = misses
}

// GetQuality returns the current quality setting under RLock.
func (c *Camera) GetQuality() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Quality
}

// SetQuality replaces the quality setting atomically.
func (c *Camera) SetQuality(q string) {
	c.mu.Lock()
	c.Quality = q
	c.mu.Unlock()
}

// SetRecord replaces the record setting atomically.
func (c *Camera) SetRecord(on bool) {
	c.mu.Lock()
	c.Record = on
	c.mu.Unlock()
}

// GetAudioOn returns the current audio-on setting under RLock.
func (c *Camera) GetAudioOn() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.AudioOn
}

// AudioCodec is go2rtc's name for the camera's sound, such as PCMU/8000/1,
// or "" when the camera sent none. known is false until go2rtc connected
// with the audio on.
func (c *Camera) AudioCodec() (codec string, known bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.audioCodec, c.audioKnown
}

// noteAudio stores the sound track of a connected stream.
func (c *Camera) noteAudio(codec string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.AudioOn {
		c.audioCodec, c.audioKnown = codec, true
	}
}

// SetAudioOn replaces the audio-on setting atomically.
func (c *Camera) SetAudioOn(on bool) {
	c.mu.Lock()
	c.AudioOn = on
	c.mu.Unlock()
}

// GetErrorCount returns the current error count under RLock.
func (c *Camera) GetErrorCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.ErrorCount
}

// Snapshot is a consistent multi-field view. Use for places that
// render several fields together (metrics page, MQTT publish, HTML
// templates) and want a single atomic capture rather than several
// individually-locked reads that could disagree.
type Snapshot struct {
	Info        wyzeapi.CameraInfo
	State       State
	Quality     string
	AudioOn     bool
	Record      bool
	ErrorCount  int
	ConnectedAt time.Time
	LastSeen    time.Time
	// ForceWebRTC reflects the runtime TUTK→WebRTC fallback. Rendered
	// as `protocol_forced` in /api/metrics so operators can tell the
	// registry default from the promoted-at-runtime state.
	ForceWebRTC bool
	// RTSP is Camera.UsesRTSP.
	RTSP bool
	// Video is whether frames are actually arriving (see video.go);
	// LastVideo is when they last did, LastError the most recent stream
	// error of go2rtc or gwell-proxy and when it was reported. Zero values
	// when unknown.
	Video       Video
	LastVideo   time.Time
	LastError   string
	LastErrorAt time.Time
	// LanSource / LanVerifiedAt / LanMisses are the LAN resolver's
	// history for the camera; see Camera.LanStatus.
	LanSource     string
	LanVerifiedAt time.Time
	LanMisses     int
	// LanAbsent is true once enough sweeps in a row missed the camera
	// that it's probably not on this LAN (see lanAbsentAfter).
	LanAbsent bool
	// PinnedIP is the operator-set address, "" when none; Info.LanIP
	// already reflects it.
	PinnedIP string
	// StreamOk is the honest verdict: streaming, and nothing says
	// otherwise. See Camera.streamOk.
	StreamOk bool
}

// streamOk is the health verdict the WebUI and /api/cameras show: the
// camera claims to be streaming and nothing contradicts it. False
// once the health poll decided video stopped arriving, or a dial
// failed with no video since (freshConnectError). A camera nobody is
// pulling is still ok, go2rtc dials on demand and idle isn't a fault.
// Caller holds the lock.
func (c *Camera) streamOk() bool {
	if c.State != StateStreaming || c.video == VideoNoVideo {
		return false
	}
	return !c.freshConnectError(time.Now())
}

// StreamOk reports the health verdict; see streamOk.
func (c *Camera) StreamOk() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.streamOk()
}

// Snapshot returns a consistent view of the camera under RLock.
func (c *Camera) Snapshot() Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	lastError, lastErrorAt := c.shownError()
	return Snapshot{
		Info:          c.info(),
		State:         c.State,
		Quality:       c.Quality,
		AudioOn:       c.AudioOn,
		Record:        c.Record,
		ErrorCount:    c.ErrorCount + c.dialFailures,
		ConnectedAt:   c.ConnectedAt,
		LastSeen:      c.LastSeen,
		ForceWebRTC:   c.forceWebRTC,
		RTSP:          c.usesRTSPLocked(),
		Video:         c.video,
		LastVideo:     c.lastVideo,
		LastError:     lastError,
		LastErrorAt:   lastErrorAt,
		LanSource:     c.lanSource,
		LanVerifiedAt: c.lanVerifiedAt,
		LanMisses:     c.lanMisses,
		LanAbsent:     c.lanAbsent(),
		PinnedIP:      c.pinnedIP,
		StreamOk:      c.streamOk(),
	}
}

// StatusJSON returns a JSON-friendly status map.
func (c *Camera) StatusJSON() map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	lastError, lastErrorAt := c.shownError()
	return map[string]any{
		"name":          c.Info.Name,
		"nickname":      c.Info.Nickname,
		"model":         c.Info.Model,
		"model_name":    c.Info.ModelName(),
		"mac":           c.Info.MAC,
		"ip":            c.info().LanIP,
		"cloud_ip":      c.Info.LanIP,
		"state":         c.State.String(),
		"quality":       c.Quality,
		"audio":         c.AudioOn,
		"record":        c.Record,
		"fw_version":    c.Info.FWVersion,
		"connected_at":  c.ConnectedAt,
		"last_seen":     c.LastSeen,
		"error_count":   c.ErrorCount + c.dialFailures,
		"video":         c.video.String(),
		"last_video":    c.lastVideo,
		"last_error":    lastError,
		"last_error_at": lastErrorAt,
		// Whether the bridge believes the camera is working, as
		// opposed to what state alone claims. See Camera.streamOk.
		"stream_ok": c.streamOk(),
		// LAN resolver history: which rung verified the address, when it
		// last verified, and how many sweeps in a row missed the camera.
		"lan_ip_source":      c.lanSource,
		"lan_ip_verified_at": c.lanVerifiedAt,
		"lan_sweep_misses":   c.lanMisses,
		"lan_absent":         c.lanAbsent(),
		"pinned_ip":          c.pinnedIP,
	}
}
