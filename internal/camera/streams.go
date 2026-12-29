package camera

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
)

// streamSet is one camera's go2rtc streams: <cam>, <cam>_sub, <cam>_tutk
// and <cam>_lens<N>. mu orders every PUT and DELETE for the camera, and each
// source is built inside the lock, so the last call goes out with the
// camera's state at that time. Manager.mu is never held across a go2rtc
// call.
type streamSet struct {
	mu      sync.Mutex
	sub     atomic.Bool // <cam>_sub was put in go2rtc
	light   atomic.Bool // <cam>_tutk was put in go2rtc
	lenses  []string    // the <cam>_lens<N> streams put in go2rtc
	removed bool        // the camera left the registry: no more PUTs
	// stopped is a stop command: no PUTs until a start. Written under mu,
	// read without it to skip a connect.
	stopped atomic.Bool
	// held is a stop that also holds across a restart of the bridge.
	// Written under mu.
	held atomic.Bool
}

// registerStream is the go2rtc half of connectCamera: hand the stream
// sources to go2rtc and move the camera to Streaming (or Error). Split
// out so the LAN IP recheck can re-register a camera whose address
// moved without re-running the resolver it just ran.
//
// A PUT gives the name a fresh stream. Viewers of the old one stay on it.
func (m *Manager) registerStream(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	cam.streams.mu.Lock()
	defer cam.streams.mu.Unlock()
	m.registerStreamLocked(ctx, go2rtc, cam)
}

// replaceStream is registerStream for a change that every viewer must get.
// The delete makes go2rtc disconnect the viewers, also the RTSP clients and
// the WebRTC players with no websocket, which DropStreamSockets cannot reach.
func (m *Manager) replaceStream(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	cam.streams.mu.Lock()
	defer cam.streams.mu.Unlock()
	if !cam.streams.removed && !cam.streams.stopped.Load() {
		m.deleteVideoLocked(ctx, go2rtc, cam)
	}
	m.registerStreamLocked(ctx, go2rtc, cam)
}

func (m *Manager) registerStreamLocked(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	if cam.streams.removed {
		return
	}
	if cam.streams.stopped.Load() {
		m.changeState(cam, StateOffline)
		return
	}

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
		m.recordRouteFailure(cam, protocol)
		return
	}

	m.log.Info().
		Str("cam", cam.Name()).
		Str("protocol", protocol).
		Msg("camera connected successfully")
	m.applySubstreamLocked(ctx, go2rtc, cam)
	m.applyLightStreamLocked(ctx, go2rtc, cam)
	m.applyLensesLocked(ctx, go2rtc, cam)
	m.changeState(cam, StateStreaming)
}

// stopStreams removes cam's go2rtc streams and takes it offline until
// startStreams. With hold, the stop also holds across a restart of the
// bridge. The camera stays in the registry. go2rtc may be nil.
func (m *Manager) stopStreams(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera, hold bool) {
	cam.streams.mu.Lock()
	defer cam.streams.mu.Unlock()
	cam.streams.stopped.Store(true)
	if hold {
		cam.streams.held.Store(true)
	}
	if go2rtc != nil {
		m.deleteStreamsLocked(ctx, go2rtc, cam)
	}
	m.changeState(cam, StateOffline)
}

// startStreams lets cam's streams go to go2rtc again after stopStreams.
func (m *Manager) startStreams(cam *Camera) {
	cam.streams.mu.Lock()
	defer cam.streams.mu.Unlock()
	cam.streams.stopped.Store(false)
	cam.streams.held.Store(false)
}

// removeStreams removes cam's go2rtc streams for good: the camera left
// the registry, and a registerStream still in flight for it does
// nothing. go2rtc may be nil; the camera is still marked removed.
func (m *Manager) removeStreams(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	cam.streams.mu.Lock()
	defer cam.streams.mu.Unlock()
	cam.streams.removed = true
	if go2rtc != nil {
		m.deleteStreamsLocked(ctx, go2rtc, cam)
	}
}

// deleteVideoLocked removes the streams with video: the main stream, the
// substream and the lenses.
func (m *Manager) deleteVideoLocked(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	name := cam.Name()
	m.deleteStream(ctx, go2rtc, name, name)
	// A substream may also come from a go2rtc that ran before this bridge
	// did, so the config decides too.
	if cam.streams.sub.Swap(false) || m.substreamWanted(name) {
		if !m.deleteStream(ctx, go2rtc, name, name+go2rtcmgr.SubstreamSuffix) {
			cam.streams.sub.Store(true)
		}
	}
	m.deleteLensesLocked(ctx, go2rtc, cam)
}

func (m *Manager) deleteStreamsLocked(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	name := cam.Name()
	m.deleteVideoLocked(ctx, go2rtc, cam)
	if cam.streams.light.Swap(false) {
		if !m.deleteStream(ctx, go2rtc, name, name+go2rtcmgr.LightSuffix) {
			cam.streams.light.Store(true)
		}
	}
	if cam.UsesGwell() && m.gwellStop != nil {
		if err := m.gwellStop(ctx, cam.GetInfo().MAC); err != nil {
			m.log.Debug().Err(err).Str("cam", name).Msg("gwell-proxy stop failed")
		}
	}
}

// deleteStream removes stream from go2rtc and says whether it is gone.
// go2rtc answers 200 for a name it does not have. A go2rtc that does not
// answer has lost its streams with its process; after a restart only
// Reregister adds them back. On false the caller keeps its flag set, so
// the next delete tries again.
func (m *Manager) deleteStream(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam, stream string) bool {
	err := go2rtc.DeleteStream(ctx, stream)
	if err == nil {
		return true
	}
	if go2rtcmgr.Unreachable(err) {
		m.log.Debug().Err(err).Str("cam", cam).Str("stream", stream).Msg("go2rtc not reachable; stream gone with it")
		return true
	}
	m.log.Warn().Err(err).Str("cam", cam).Str("stream", stream).Msg("failed to delete stream from go2rtc")
	return false
}

// substreamWanted says whether the config asks for a substream of name.
func (m *Manager) substreamWanted(name string) bool {
	return m.cfg.CamSubstreamWidth(name) > 0 || m.cfg.CamFullSubstream(name) || m.cfg.CamSubstream(name)
}

// substreamSource is the go2rtc source of cam's substream, or "" for
// none: the SUBSTREAM_WIDTH transcode, else the full-size one of
// SUBSTREAM_CODEC, else with SUBSTREAM the SD channel of a TUTK
// camera or of the camera's RTSP server.
// A TUTK camera with one resolution has no SD
// channel. A WebRTC camera gets a copy of its main stream, or a
// WebRTCSubstreamWidth transcode when the main stream asks for a
// profile: a second KVS session can break the first. A Lake camera
// gets the transcode, which is also H.264 where the camera sends HEVC.
func (m *Manager) substreamSource(cam *Camera) string {
	name := cam.Name()
	if width := m.cfg.CamSubstreamWidth(name); width > 0 {
		return go2rtcmgr.SubstreamSource(name, width)
	}
	if m.cfg.CamFullSubstream(name) {
		return go2rtcmgr.FullSubstreamSource(name)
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
	case "rtsp":
		return cam.rtspStream("sd")
	case "webrtc":
		if p := m.webrtcProfile(cam); p == "" || p == "none" || !m.cfg.SubstreamPresets() {
			return go2rtcmgr.CopySubstreamSource(name)
		}
		return go2rtcmgr.SubstreamSource(name, config.WebRTCSubstreamWidth)
	case "lake":
		if !m.cfg.SubstreamPresets() {
			return go2rtcmgr.CopySubstreamSource(name)
		}
		return go2rtcmgr.SubstreamSource(name, config.WebRTCSubstreamWidth)
	}
	return ""
}

// HasSubstream says whether camera name has a <name>_sub stream.
func (m *Manager) HasSubstream(name string) bool {
	cam := m.GetCamera(name)
	return cam != nil && m.substreamSource(cam) != ""
}

// applySubstreamLocked adds cam's substream when it has one. It removes
// one left from a protocol that had it, such as TUTK before the WebRTC
// fallback. Call with cam.streams.mu held.
func (m *Manager) applySubstreamLocked(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	name := cam.Name()
	sub := name + go2rtcmgr.SubstreamSuffix
	src := m.substreamSource(cam)
	if src == "" {
		if cam.streams.sub.Swap(false) || m.substreamWanted(name) {
			if !m.deleteStream(ctx, go2rtc, name, sub) {
				cam.streams.sub.Store(true)
			}
			if m.substreamWanted(name) && cam.GetInfo().HasFixedResolution() {
				m.log.Info().Str("cam", name).Msg("camera has one resolution, no SD substream; SUBSTREAM_WIDTH makes a smaller one")
			}
		}
		return
	}
	if err := go2rtc.AddStream(ctx, sub, src); err != nil {
		m.log.Warn().Err(err).Str("cam", name).Str("stream", sub).Msg("failed to add substream to go2rtc")
		return
	}
	cam.streams.sub.Store(true)
}

// lightStreamSource is the TUTK source of the go2rtc stream that carries
// commands for cam, or "" for none. A camera with a local light that
// streams over WebRTC has one for the light, and a TUTK camera that
// streams from its RTSP server has one for each command. A TUTK camera's
// own stream does it.
func (m *Manager) lightStreamSource(cam *Camera) string {
	info := cam.GetInfo()
	if info.P2PID == "" || info.ENR == "" {
		return ""
	}
	switch _, protocol := m.streamSourceFor(cam); {
	case protocol == "webrtc" && info.HasLocalLight():
	case protocol == "rtsp" && cam.UsesTUTK():
	default:
		return ""
	}
	if info.LanIP == "" || info.LanIP == "0.0.0.0" {
		return ""
	}
	return cam.StreamURL()
}

// HasLightStream says whether cam gets a light stream when it connects.
func (m *Manager) HasLightStream(cam *Camera) bool { return m.lightStreamSource(cam) != "" }

// LightStream is the go2rtc stream for name's commands when the video is
// not TUTK, or "". See lightStreamSource.
func (m *Manager) LightStream(name string) string {
	cam := m.GetCamera(name)
	if cam == nil || !cam.streams.light.Load() {
		return ""
	}
	return name + go2rtcmgr.LightSuffix
}

// applyLightStreamLocked adds or removes cam's light stream. go2rtc
// dials it only for a command (wake=control), never for video unless a
// client opens it. Call with cam.streams.mu held.
func (m *Manager) applyLightStreamLocked(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	name := cam.Name() + go2rtcmgr.LightSuffix
	src := m.lightStreamSource(cam)
	if src == "" {
		if cam.streams.light.Swap(false) && !m.deleteStream(ctx, go2rtc, cam.Name(), name) {
			cam.streams.light.Store(true)
		}
		return
	}
	if err := go2rtc.AddStream(ctx, name, src); err != nil {
		m.log.Warn().Err(err).Str("cam", cam.Name()).Msg("failed to add light stream to go2rtc")
		return
	}
	cam.streams.light.Store(true)
}
