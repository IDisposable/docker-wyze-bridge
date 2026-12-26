package camera

import (
	"context"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
)

// SetAudio saves the audio choice of a camera and applies it.
func (m *Manager) SetAudio(ctx context.Context, name string, on bool) error {
	value := "off"
	if on {
		value = "on"
	}
	return m.SetOption(ctx, name, config.OptAudio, value)
}

// applyAudio turns cam's audio on or off. A streaming TUTK or Lake camera is
// registered again: the wyze:// URL carries audio=false, and a Lake session
// reads the setting when it starts.
func (m *Manager) applyAudio(ctx context.Context, cam *Camera, on bool) {
	before := cam.GetAudioOn()
	cam.SetAudioOn(on)
	if before == on || cam.GetState() != StateStreaming {
		return
	}
	if _, protocol := m.streamSourceFor(cam); protocol != "tutk" && protocol != "rtsp" && protocol != "lake" {
		return
	}
	go2rtc := m.go2rtcClient()
	if go2rtc == nil {
		return
	}
	m.registerStream(ctx, go2rtc, cam)
	if cam.GetState() == StateStreaming && m.onStreamRestart != nil {
		reason := "audio off"
		if on {
			reason = "audio on"
		}
		m.onStreamRestart(cam, reason)
	}
}
