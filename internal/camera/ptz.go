package camera

import (
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// PTZInverter has PTZInvert and the flip settings, for each client that
// moves a camera.
func (m *Manager) PTZInverter() *wyzectl.Inverter { return m.ptzInverter }

// PTZInvert is the direction rule of a pan camera: PTZ_INVERT_<CAM>, else
// "follow" for a model whose motor directions are known to be the ones of
// an upside-down mount, and "no" for the others.
func (m *Manager) PTZInvert(name string) wyzectl.Invert {
	cam := m.GetCamera(name)
	upsideDown := cam != nil && wyzeapi.ModelSpecFor(cam.GetInfo().Model).PTZUpsideDown
	switch mode := m.cfg.CamPTZInvert(name); {
	case mode == config.PTZInvertYes:
		return wyzectl.InvertAlways
	case mode == config.PTZInvertNo:
		return wyzectl.InvertNever
	case upsideDown:
		return wyzectl.InvertUnflipped
	case mode == config.PTZInvertFollow:
		return wyzectl.InvertFlipped
	}
	return wyzectl.InvertNever
}
