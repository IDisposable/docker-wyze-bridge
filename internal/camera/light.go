package camera

import (
	"context"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
)

// lightStreamSource is the TUTK source of the go2rtc stream that carries
// light commands for cam, or "" for none. Only a camera with a local light
// that streams over WebRTC has one; a TUTK camera's own stream does it.
func (m *Manager) lightStreamSource(cam *Camera) string {
	info := cam.GetInfo()
	if !info.HasLocalLight() || info.P2PID == "" || info.ENR == "" {
		return ""
	}
	if _, protocol := m.streamSourceFor(cam); protocol != "webrtc" {
		return ""
	}
	if info.LanIP == "" || info.LanIP == "0.0.0.0" {
		return ""
	}
	return cam.StreamURL()
}

// LightStream is the go2rtc stream for name's light commands when the
// camera streams over WebRTC, or "".
func (m *Manager) LightStream(name string) string {
	m.lightMu.Lock()
	ok := m.lightStreams[name]
	m.lightMu.Unlock()
	if !ok {
		return ""
	}
	return name + go2rtcmgr.LightSuffix
}

// addLightStream adds or removes cam's light stream. go2rtc dials it only
// for a command (wake=control), never for video unless a client opens it.
func (m *Manager) addLightStream(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	name := cam.Name()
	src := m.lightStreamSource(cam)
	m.lightMu.Lock()
	had := m.lightStreams[name]
	if src == "" {
		delete(m.lightStreams, name)
	}
	m.lightMu.Unlock()
	if src == "" {
		if had {
			_ = go2rtc.DeleteStream(ctx, name+go2rtcmgr.LightSuffix)
		}
		return
	}
	if err := go2rtc.AddStream(ctx, name+go2rtcmgr.LightSuffix, src); err != nil {
		m.log.Warn().Err(err).Str("cam", name).Msg("failed to add light stream to go2rtc")
		return
	}
	m.lightMu.Lock()
	if m.lightStreams == nil {
		m.lightStreams = make(map[string]bool)
	}
	m.lightStreams[name] = true
	m.lightMu.Unlock()
}

// deleteLightStream removes name's light stream when it has one.
func (m *Manager) deleteLightStream(ctx context.Context, go2rtc *go2rtcmgr.APIClient, name string) {
	m.lightMu.Lock()
	had := m.lightStreams[name]
	delete(m.lightStreams, name)
	m.lightMu.Unlock()
	if had {
		_ = go2rtc.DeleteStream(ctx, name+go2rtcmgr.LightSuffix)
	}
}
