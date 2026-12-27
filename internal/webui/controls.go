package webui

import (
	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
)

// settingsTab is one tab of the camera page's settings drawer.
type settingsTab struct {
	Name     string
	Controls []settingsControl
	// PTZ adds the pan and tilt pad.
	PTZ bool
	// Device adds the photo, power and reboot buttons.
	Device bool
	// Bridge has the settings of the bridge for this camera.
	Bridge []bridgeOption
}

type settingsControl struct {
	camcmd.Control
	// Hidden until the camera reports the setting.
	Hidden bool
}

// settingPaths says which ways to cam its settings have.
func (s *Server) settingPaths(cam *camera.Camera, snap camera.Snapshot) camcmd.Paths {
	return camcmd.Paths{
		Info:  snap.Info,
		TUTK:  protocolFor(snap.Info, snap.ForceWebRTC) == "tutk" || s.camMgr.HasLightStream(cam),
		Cloud: s.cloud != nil,
		Gwell: s.gwell != nil,
	}
}

// settingsTabs lists the settings that the camera takes. A tab with none is
// absent.
func (s *Server) settingsTabs(snap camera.Snapshot, paths camcmd.Paths) []settingsTab {
	var tabs []settingsTab
	// PTZ uses the TUTK control channel, or the Lake or Gwell video session.
	if snap.Info.IsPanCam() && (snap.Info.IsLakeStreamer() || protocolFor(snap.Info, snap.ForceWebRTC) == "tutk" || paths.Gwell && protocolOf(snap) == "gwell") {
		tabs = append(tabs, settingsTab{Name: "Pan / Tilt", PTZ: true})
	}
	for _, group := range camcmd.Groups {
		tab := settingsTab{Name: group, Device: group == camcmd.Device}
		for _, ctl := range camcmd.Controls {
			if ctl.Group != group || !paths.Has(ctl.Property) || ctl.Property == "siren" && !s.cfg.SirenEnabled {
				continue
			}
			tab.Controls = append(tab.Controls, settingsControl{ctl, ctl.Reported && paths.TUTK})
		}
		if len(tab.Controls) > 0 || tab.Device {
			tabs = append(tabs, tab)
		}
	}
	return tabs
}
