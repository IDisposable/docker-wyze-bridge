package camera

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// Video is what the bridge actually knows about frames arriving, as
// opposed to State, which only says whether go2rtc accepted the stream.
// go2rtc dials a camera lazily when a consumer pulls, so a camera can sit
// at StateStreaming for hours while every pull times out. Two signals
// close that gap: the per-producer byte counters and dial error that
// HealthCheck reads every 30s, and the stream errors go2rtc prints to its
// log (RecordStreamError).
type Video int

const (
	VideoUnknown Video = iota // not polled yet, or not streaming
	VideoIdle                 // nobody is pulling; go2rtc hasn't dialed
	VideoLive                 // bytes arrived since the previous poll
	VideoNoVideo              // pulled or connected, but nothing arrived for two polls, or go2rtc reported a stream error
)

// String renders the value the WebUI and /api/cameras use.
func (v Video) String() string {
	switch v {
	case VideoIdle:
		return "idle"
	case VideoLive:
		return "live"
	case VideoNoVideo:
		return "no_video"
	default:
		return "unknown"
	}
}

// stalledPollsForNoVideo is how many consecutive polls without new
// bytes it takes to call a pulled stream dead: a dial takes a few
// seconds and the health poll is 30s, so one quiet poll is normal.
const stalledPollsForNoVideo = 2

// observeFlow folds one health poll into the camera's video status and
// reports the transition. bytes is go2rtc's running total for the
// producer; it drops back toward zero when go2rtc reconnects, which
// counts as fresh flow rather than as nothing arriving.
func (c *Camera) observeFlow(connected bool, consumers int, bytes int, now time.Time) (old, cur Video) {
	c.mu.Lock()
	defer c.mu.Unlock()
	old = c.video
	switch {
	case connected && bytes != c.lastBytes:
		c.video = VideoLive
		c.lastVideo = now
		c.stalledPolls = 0
		// Video arriving heals whatever recordError counted and the
		// retry backoff with it; lastError stays as history.
		c.dialFailures = 0
		c.stuckPolls = 0
		c.videoFailStreak = 0
		c.tutkFailStreak = 0
		c.promotedWebRTCFailStreak = 0
	case !connected && consumers == 0:
		c.video = VideoIdle
		c.stalledPolls = 0
	default:
		// Someone wants video (or go2rtc is connected) and nothing new
		// arrived. Give it one more poll before calling it.
		c.stalledPolls++
		if c.stalledPolls >= stalledPollsForNoVideo {
			c.video = VideoNoVideo
		}
	}
	c.lastBytes = bytes
	return old, c.video
}

// resetFlow forgets the poll-to-poll bookkeeping when a camera leaves
// StateStreaming; lastVideo and lastError are history and stay.
func (c *Camera) resetFlow() {
	c.video = VideoUnknown
	c.lastBytes = 0
	c.stalledPolls = 0
	c.stuckPolls = 0
	c.videoFailStreak = 0
}

// recordError stores the latest go2rtc stream error. An error is a
// stronger signal than two quiet polls, so the status flips to
// VideoNoVideo at once. Returns the transition.
//
// A failed dial also counts: dialFailures is part of the error_count
// /api/cameras and the WebUI show, and a camera whose every dial
// times out reading error_count 0 is the lie this stops. The state
// machine and its own ErrorCount are left alone on purpose: a log
// line attributed to this camera shouldn't be able to knock a working
// stream out of StateStreaming, or stretch its reconnect backoff, by
// itself.
func (c *Camera) recordError(msg string, at time.Time) (old, cur Video) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastError = msg
	c.lastErrorAt = at
	if ConnectError(msg) {
		c.dialFailures++
	}
	old = c.video
	c.video = VideoNoVideo
	return old, c.video
}

// shownError is the last error for the user. gwell-proxy knows why there is no
// video, so its reason stays in front of a later go2rtc error, until video
// comes or the camera changes its protocol. Caller holds the lock.
func (c *Camera) shownError() (string, time.Time) {
	if c.gwellErrorAt.IsZero() {
		return c.lastError, c.lastErrorAt
	}
	over := c.lastVideo.After(c.gwellErrorAt) || c.protocolChangedAt.After(c.gwellErrorAt)
	if over && c.lastErrorAt.After(c.gwellErrorAt) {
		return c.lastError, c.lastErrorAt
	}
	return c.gwellError, c.gwellErrorAt
}

// recordGwellError stores why gwell-proxy got no video. Returns the
// transition.
func (c *Camera) recordGwellError(reason string, at time.Time) (old, cur Video) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gwellError, c.gwellErrorAt = reason, at
	old = c.video
	c.video = VideoNoVideo
	return old, c.video
}

// RecordGwellError gives the camera with this MAC the reason that its Gwell
// session gave no video. gwell-proxy connects again by itself.
func (m *Manager) RecordGwellError(mac, reason string, at time.Time) {
	for _, cam := range m.Cameras() {
		if !strings.EqualFold(cam.GetInfo().MAC, mac) {
			continue
		}
		if _, protocol := m.streamSourceFor(cam); protocol != "gwell" {
			return
		}
		reason = "gwell: " + reason
		old, cur := cam.recordGwellError(reason, at)
		m.log.Warn().Str("cam", cam.Name()).Str("error", reason).Msg("gwell-proxy got no video")
		if m.onStreamError != nil {
			m.onStreamError(cam, reason)
		}
		if old != cur && m.onVideoChange != nil {
			m.onVideoChange(cam, old, cur)
		}
		return
	}
}

// AddPuller counts a browser socket for this stream opening (+1) or
// closing (-1); see Camera.pullers.
func (c *Camera) AddPuller(delta int) {
	c.mu.Lock()
	c.pullers += delta
	if delta > 0 {
		c.pulledAt = time.Now()
	}
	if c.pullers < 0 {
		c.pullers = 0
	}
	c.mu.Unlock()
}

// Pullers returns how many browser sockets are open for the stream.
func (c *Camera) Pullers() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.pullers
}

// Video returns the current video status under RLock.
func (c *Camera) Video() Video {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.video
}

// OnVideoChange registers a callback for a camera's video status
// changing (live ↔ idle ↔ no video). Fires outside the camera lock.
func (m *Manager) OnVideoChange(fn func(cam *Camera, old, cur Video)) {
	m.onVideoChange = fn
}

// OnStreamRestart registers a callback for the bridge having replaced a
// camera's go2rtc stream, with the reason (its connection went silent,
// say). Whoever is still attached to the old stream has to reconnect to
// reach the new one; the WebUI drops its players' sockets so they do.
func (m *Manager) OnStreamRestart(fn func(cam *Camera, reason string)) {
	m.onStreamRestart = fn
}

// OnStreamError registers a callback for go2rtc or gwell-proxy reporting an
// error on a camera's stream, after the camera has recorded it.
func (m *Manager) OnStreamError(fn func(cam *Camera, msg string)) {
	m.onStreamError = fn
}

// observeVideo is HealthCheck's per-camera step: fold the stream's
// producer counters into the camera and announce any change. restart
// false only tracks status, for streams whose publisher restarts
// itself (gwell-proxy).
func (m *Manager) observeVideo(cam *Camera, info *go2rtcmgr.StreamInfo, now time.Time, restart bool) {
	connected, consumers, bytes, hasVideo := false, 0, 0, false
	if info != nil {
		connected = info.ProducerConnected()
		consumers = len(info.Consumers)
		if connected {
			cam.noteAudio(info.AudioCodec())
		}
		// Count the video track alone where go2rtc says which track is
		// which, so audio still flowing can't pass for video. When it
		// doesn't say (not dialed yet, or an older go2rtc) the producer
		// total is the honest fallback rather than reading zero as dead.
		if vb, known := info.VideoBytes(); known {
			bytes, hasVideo = vb, connected && info.HasVideoReceiver()
		} else {
			bytes, hasVideo = info.ProducerBytes(), connected
		}
	}
	// A browser waiting on the /ws proxy is a consumer go2rtc doesn't
	// list until it can feed it.
	if p := cam.Pullers(); p > consumers {
		consumers = p
	}
	old, cur := cam.observeFlow(connected, consumers, bytes, now)
	if restart {
		m.restartIfFrozen(cam, cur, connected, consumers, now)
		m.retryIfStalled(cam, hasVideo, consumers, now)
	}
	if old == cur {
		return
	}
	m.log.Info().
		Str("cam", cam.Name()).
		Str("from", old.String()).
		Str("to", cur.String()).
		Bool("connected", connected).
		Int("consumers", consumers).
		Msg("video status changed")
	if m.onVideoChange != nil {
		m.onVideoChange(cam, old, cur)
	}
}

// errorRecheckGap bounds how often a go2rtc error may trigger a LAN IP
// recheck for the same camera. go2rtc retries a pulled stream every
// few seconds, and one ARP probe a minute is plenty to catch a move.
const errorRecheckGap = time.Minute

// frozenRestartGap is the least time between two restarts of the same
// camera's stream, so a camera that keeps going silent is retried every
// couple of minutes rather than on every poll.
const frozenRestartGap = 2 * time.Minute

// errorFreshFor bounds how long a failed dial keeps arming a retry.
// go2rtc only reports an error when something pulls, so errors that
// keep coming mean something still wants video and isn't getting it:
// a panel's ffmpeg copy redialing every few seconds, say, or the
// snapshot timer. Once they stop the camera is just idle and on
// demand, and retrying it would be churn for a stream nobody has
// asked for since.
const errorFreshFor = 10 * time.Minute

// stuckPollsForRetry is how many health polls running a stream can
// sit with consumers attached and no video track before it's
// restarted. The poll is 30s and a cold V3 can take 40s to answer a
// dial, so this is a couple of minutes of somebody watching nothing.
const stuckPollsForRetry = 5

// retryBackoffBase and retryBackoffMax bound the gap between restarts
// of the same camera that didn't bring video back: 30s, 1m, 2m and so
// on up to the cap, so a camera that is really off the network gets
// one dial every ten minutes rather than one per poll. A camera the
// LAN resolver hasn't heard at all is skipped outright; see
// retryIfStalled.
const (
	retryBackoffBase = 30 * time.Second
	retryBackoffMax  = 10 * time.Minute
)

// retryBackoff is this camera's current gap, widening with each
// restart that didn't help. Caller holds the lock.
func (c *Camera) retryBackoff() time.Duration {
	d := retryBackoffBase
	for i := 0; i < c.videoFailStreak; i++ {
		d *= 2
		if d >= retryBackoffMax {
			return retryBackoffMax
		}
	}
	return d
}

// resetRetry starts the retry waits of the camera from the beginning.
// The restart that the caller does counts as the last one.
func (c *Camera) resetRetry(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ErrorCount = 0
	c.videoFailStreak = 0
	c.stuckPolls = 0
	c.lastRestart = now
}

// freshConnectError reports a failed dial nothing has healed: the
// last error was a connect failure, no video has arrived since, and
// it's recent enough that something is still asking and still not
// getting it (errorFreshFor). Caller holds the lock.
func (c *Camera) freshConnectError(now time.Time) bool {
	if c.lastErrorAt.IsZero() || !ConnectError(c.lastError) {
		return false
	}
	if !c.lastErrorAt.After(c.lastVideo) {
		return false
	}
	if !c.protocolChangedAt.IsZero() && !c.lastErrorAt.After(c.protocolChangedAt) {
		return false
	}
	return now.Sub(c.lastErrorAt) < errorFreshFor
}

// sweepFailed reports that the last error is a port sweep with no answer.
func (c *Camera) sweepFailed() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return strings.Contains(c.lastError, "port sweep")
}

// dialGrace is the time that a dial can take before it gives video or an
// error. go2rtc waits up to 60 s for a WebRTC (KVS) camera.
const dialGrace = 65 * time.Second

// dialing reports a player that connected after the last error, so go2rtc
// can still be in its dial. Caller holds the lock.
func (c *Camera) dialing(now time.Time) bool {
	return c.pullers > 0 && c.pulledAt.After(c.lastErrorAt) && now.Sub(c.pulledAt) < dialGrace
}

// restartIfFrozen replaces a TUTK, WebRTC or Lake stream whose connection to
// the camera is up but has carried nothing for two polls while someone
// waits on it. go2rtc keeps such a session open indefinitely: a V3 that
// drops off Wi-Fi mid-stream, or a WebRTC/KVS camera whose SDP negotiated
// a video track that stopped delivering (or never delivered) bytes,
// leaves a producer with a remote address and frozen byte counters.
// Every new viewer joins that same dead producer, and only Restart Stream
// brings the picture back. This does the same, at most once per
// frozenRestartGap.
//
// Gwell P2P streams are left alone: gwell-proxy reconnects a silent
// P2P session itself and ends a reader that gets no video. A stream
// that is pulled but not yet connected is left alone so go2rtc isn't
// interrupted mid-dial.
func (m *Manager) restartIfFrozen(cam *Camera, cur Video, connected bool, consumers int, now time.Time) {
	if cur != VideoNoVideo || !connected || consumers == 0 {
		return
	}
	if _, protocol := m.streamSourceFor(cam); protocol != "tutk" && protocol != "rtsp" && protocol != "webrtc" && protocol != "lake" {
		return
	}
	m.restartStream(cam, "connected but silent", now, frozenRestartGap)
}

// retryIfStalled restarts the go2rtc stream of a camera that claims
// to be streaming and isn't delivering, so it doesn't sit dead until
// somebody presses Restart Stream. Two shapes qualify:
//
//   - A failed dial nothing has healed (freshConnectError): this is
//     Driveway's twelve hours, a camera that never answered at the
//     address go2rtc dialed, with every pull timing out and nothing
//     tying that to the camera.
//   - Consumers attached and no video track: somebody is watching,
//     directly or through a copy of the stream, and go2rtc's producer
//     has nothing to give them, for stuckPollsForRetry polls running.
//
// A camera nobody is pulling is left alone. go2rtc dials when a
// consumer asks, so an on-demand camera with no consumers has no
// video and that's fine; restarting it would be churn for nothing.
// Each restart that doesn't bring video back doubles the wait before
// the next (retryBackoff), and a camera the LAN resolver can't hear
// at all is skipped: two sweeps with no answer to its MAC means it
// isn't here and the dial would fail the same way. A camera that go2rtc
// can find on another network is not skipped (HasRemote).
//
// A player that connected after the failed dial has started a new dial. A
// restart would drop that player, and go2rtc would dial the camera a second
// time while the first dial still runs. So the failure counts, but the
// stream stays, unless the protocol changes.
func (m *Manager) retryIfStalled(cam *Camera, hasVideo bool, consumers int, now time.Time) {
	if cam.GetState() != StateStreaming {
		return
	}
	info := cam.GetInfo()
	if cam.Snapshot().LanAbsent && !(info.IsTutkStreamer() && info.HasRemote()) {
		return
	}

	cam.mu.Lock()
	unhealed := cam.freshConnectError(now)
	if consumers > 0 && !hasVideo {
		cam.stuckPolls++
	} else {
		cam.stuckPolls = 0
	}
	stuck := cam.stuckPolls >= stuckPollsForRetry
	gap := cam.retryBackoff()
	dialing := !stuck && cam.dialing(now)
	cam.mu.Unlock()

	if !unhealed && !stuck {
		return
	}
	reason := "no video since a failed dial"
	if !unhealed {
		reason = "consumers attached but no video arriving"
	}
	go2rtc, prevRestart := m.claimRestart(cam, now, gap)
	if go2rtc == nil {
		return
	}
	// Only count this restart toward protocol fallback when we have new
	// evidence that the current protocol failed since the last restart:
	// either active consumers sat stuck for stuckPollsForRetry polls, or
	// go2rtc reported a new connect error after prevRestart. Idle
	// backoff retries on the same pre-restart error still widen backoff
	// as normal, without burning strikes on dials go2rtc never attempted.
	cam.mu.RLock()
	newDialFailure := stuck || (unhealed && (prevRestart.IsZero() || cam.lastErrorAt.After(prevRestart)))
	cam.mu.RUnlock()

	var switched bool
	if newDialFailure {
		_, protocol := m.streamSourceFor(cam)
		switch protocol {
		case "rtsp":
			if m.recordRouteFailureAt(cam, protocol, now) {
				reason = "left the RTSP server after repeated failures"
				switched = true
			}
		case "tutk", "gwell":
			if m.recordRouteFailureAt(cam, protocol, now) {
				reason = "promoted to WebRTC after repeated failures"
				switched = true
			}
		case "webrtc":
			if m.recordPromotedWebRTCFailureAt(cam, protocol, now) {
				reason = "demoted from WebRTC after promoted WebRTC failed"
				switched = true
			}
		}
	}
	cam.mu.Lock()
	if switched {
		cam.videoFailStreak = 0
	} else {
		cam.videoFailStreak++
	}
	cam.stuckPolls = 0
	cam.mu.Unlock()
	if dialing && !switched {
		m.log.Debug().Str("cam", cam.Name()).Msg("a player is connecting, stream not restarted")
		return
	}
	m.launchRestart(go2rtc, cam, reason, gap)
}

// claimRestart returns the go2rtc client and the previous lastRestart
// timestamp (before stamping now) if at least gap has elapsed since the
// previous restart; otherwise nil.
func (m *Manager) claimRestart(cam *Camera, now time.Time, gap time.Duration) (*go2rtcmgr.APIClient, time.Time) {
	go2rtc := m.go2rtcClient()
	if go2rtc == nil {
		return nil, time.Time{}
	}
	cam.mu.Lock()
	prev := cam.lastRestart
	due := prev.IsZero() || now.Sub(prev) >= gap
	if due {
		cam.lastRestart = now
	}
	cam.mu.Unlock()
	if !due {
		return nil, time.Time{}
	}
	return go2rtc, prev
}

// launchRestart puts a camera's go2rtc stream back (a PUT, which gives
// the name a fresh stream) and tells players to reconnect.
func (m *Manager) launchRestart(go2rtc *go2rtcmgr.APIClient, cam *Camera, reason string, gap time.Duration) {
	m.log.Warn().Str("cam", cam.Name()).Str("reason", reason).Dur("next_in", gap).
		Msg("restarting a stream with no video")
	safe.Go(safe.Name{"stream restart", cam.Name()}, func() {
		m.registerStream(context.Background(), go2rtc, cam)
		if cam.GetState() == StateStreaming && m.onStreamRestart != nil {
			m.onStreamRestart(cam, reason)
		}
	})
}

// restartStream puts a camera's go2rtc stream back (a PUT, which
// gives the name a fresh stream), at most once per gap, and tells the
// players to reconnect. Reports whether it started one.
func (m *Manager) restartStream(cam *Camera, reason string, now time.Time, gap time.Duration) bool {
	go2rtc, _ := m.claimRestart(cam, now, gap)
	if go2rtc == nil {
		return false
	}
	m.launchRestart(go2rtc, cam, reason, gap)
	return true
}

// consumerSideError reports go2rtc errors about what a consumer asked
// for rather than about the camera (a snapshot wanting JPEG from an
// H264 stream, say). They don't say anything about video arriving.
func consumerSideError(msg string) bool {
	return strings.Contains(msg, "codecs not matched")
}

// ConnectError reports a go2rtc error that means the dial to the
// camera itself failed (TUTK discovery/K10001 timeouts, or WebRTC/KVS
// signaling and bootstrap failures). Those count against the camera;
// mid-stream drops such as websocket close 1006 are recorded and left
// at that.
func ConnectError(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "connect failed") ||
		strings.Contains(lower, "discovery timeout") ||
		strings.Contains(lower, "no answer") ||
		strings.Contains(lower, "timeout waiting for response") ||
		strings.Contains(lower, "failed: context deadline exceeded") ||
		strings.Contains(lower, "no connection before the timeout") ||
		strings.Contains(lower, "webrtc: failed") ||
		strings.Contains(lower, "i/o timeout") ||
		strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "no route to host") ||
		strings.Contains(lower, "bad handshake") ||
		rtspLoginRefused(lower) ||
		strings.Contains(lower, "get_streams") ||
		strings.Contains(lower, "502 bad gateway") ||
		strings.Contains(lower, "503 service unavailable")
}

// sourceWordRE splits a producer source into the words a stream name
// could be: rtsp://127.0.0.1:8554/driveway_bedb?video, ffmpeg:
// front_door#video=mjpeg and the -i inside an exec: line all carry the
// name between punctuation. Camera names are \w and - only, so a
// camera called bedb can't match inside driveway_bedb.
var sourceWordRE = regexp.MustCompile(`[\w-]+`)

// noteCopyStreams records which go2rtc streams only re-serve a
// camera's stream. A dashboard panel or a recording leg sits in the
// table under its own name (panel_driveway_bedb) with the camera's
// stream as its source, and go2rtc reports a failed dial against
// whichever stream it was serving at the time; without this the error
// lands on a name no camera answers to and is dropped. Rebuilt from
// the whole table on every health poll, so it follows streams coming
// and going.
func (m *Manager) noteCopyStreams(streams map[string]*go2rtcmgr.StreamInfo) {
	m.mu.RLock()
	names := make(map[string]bool, len(m.cameras))
	for name := range m.cameras {
		names[name] = true
	}
	m.mu.RUnlock()

	copies := make(map[string]string)
	for streamName, info := range streams {
		if streamName == "" || info == nil || names[streamName] {
			continue
		}
		for _, p := range info.Producers {
			cam := ""
			for _, word := range sourceWordRE.FindAllString(p.SourceURL(), -1) {
				if names[word] {
					cam = word
					break
				}
			}
			if cam != "" {
				copies[streamName] = cam
				break
			}
		}
	}

	m.mu.Lock()
	m.copies = copies
	m.mu.Unlock()
}

// resolveStreamName maps a go2rtc stream name to the camera whose
// video it carries, "" when none. A camera's own name first, then the
// copies learned at the last health poll, then a name that ends in
// "_<camera>" so a copy made since that poll still lands
// (panel_driveway_bedb → driveway_bedb).
func (m *Manager) resolveStreamName(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.cameras[name]; ok {
		return name
	}
	if cam, ok := m.copies[name]; ok {
		return cam
	}
	best := ""
	for cam := range m.cameras {
		if len(cam) > len(best) && strings.HasSuffix(name, "_"+cam) {
			best = cam
		}
	}
	return best
}

// RecordSnapshotError reports a snapshot go2rtc couldn't serve. go2rtc
// dials the camera for a frame, so when it answers with an error that
// is the camera not answering, and it reaches go2rtc's log as an
// [api.mjpeg] line with no stream= token to attribute it by. The
// caller knows which camera it asked for, so it lands there. Only
// go2rtc's own answer counts: our client giving up first (10s, and a
// dozing V3 can take 40s to send a frame) or the browser cancelling
// says nothing about the camera.
func (m *Manager) RecordSnapshotError(ctx context.Context, name string, err error) {
	var answer *go2rtcmgr.StatusError
	if err == nil || !errors.As(err, &answer) {
		m.log.Debug().Err(err).Str("cam", name).Msg("snapshot failed without an answer from go2rtc; not recorded")
		return
	}
	m.RecordStreamError(ctx, name, "snapshot: "+strings.TrimPrefix(answer.Body, "streams: "))
}

// noteDialError records the dial error that go2rtc shows for the stream.
// The log has the errors of a viewer's dial, and this also finds the ones
// of a reconnect. An error that the log reported first is not new.
func (m *Manager) noteDialError(ctx context.Context, cam *Camera, info *go2rtcmgr.StreamInfo) {
	msg, at := info.DialError()
	if msg == "" {
		return
	}
	cam.mu.RLock()
	known := !at.After(cam.lastErrorAt)
	cam.mu.RUnlock()
	if known {
		return
	}
	// A LAN recheck can take a second or two.
	safe.Go(safe.Name{"stream error", cam.Name()}, func() { m.RecordStreamError(ctx, cam.Name(), msg) })
}

// RecordStreamError attributes a go2rtc stream error to a camera: it
// lands on the card and the detail page, flips the video status to
// no_video, and — for a TUTK camera whose discovery timed out — kicks
// an immediate LAN IP recheck instead of waiting for the next
// scheduled one, since a stale address is the usual cause. The name
// may be a copy of a camera's stream; see resolveStreamName.
func (m *Manager) RecordStreamError(ctx context.Context, name, msg string) {
	resolved := m.resolveStreamName(name)
	if resolved == "" {
		m.log.Debug().Str("stream", name).Str("error", msg).Msg("go2rtc stream error for a stream that isn't a camera's")
		return
	}
	cam := m.GetCamera(resolved)
	if cam == nil {
		return
	}
	if resolved != name {
		m.log.Debug().Str("stream", name).Str("cam", resolved).Msg("go2rtc stream error on a copy; attributing it to the camera")
		name = resolved
	}
	if consumerSideError(msg) {
		m.log.Debug().Str("cam", name).Str("error", msg).Msg("go2rtc consumer error (not the camera's)")
		return
	}
	_, protocol := m.streamSourceFor(cam)
	now := time.Now()
	old, cur := cam.recordError(msg, now)
	m.log.Warn().Str("cam", name).Str("error", msg).Msg("go2rtc reported a stream error")
	if m.onStreamError != nil {
		m.onStreamError(cam, msg)
	}
	if old != cur && m.onVideoChange != nil {
		m.onVideoChange(cam, old, cur)
	}
	if protocol == "rtsp" && rtspLoginRefused(msg) {
		m.leaveRefusedRTSP(ctx, cam, now)
		return
	}
	if !strings.Contains(msg, "discovery timeout") {
		return
	}
	if protocol != "tutk" {
		return
	}
	cam.mu.Lock()
	due := cam.lastErrorRecheck.IsZero() || now.Sub(cam.lastErrorRecheck) >= errorRecheckGap
	if due {
		cam.lastErrorRecheck = now
	}
	cam.mu.Unlock()
	if !due {
		return
	}
	r := m.lanResolver()
	go2rtc := m.go2rtcClient()
	if r == nil || go2rtc == nil {
		return
	}
	m.log.Debug().Str("cam", name).Msg("discovery timeout: rechecking LAN IP now")
	m.recheckLanIP(ctx, r, go2rtc, cam)
}
