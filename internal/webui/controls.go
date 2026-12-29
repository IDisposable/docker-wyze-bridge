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

// blockedSetting gives the reason when the configuration does not allow
// property, else "".
func (s *Server) blockedSetting(property string) string {
	switch {
	case property == "siren" && (s.cfg == nil || !s.cfg.SirenEnabled):
		return "siren is off; set SIREN_ENABLED=true to allow it"
	case property == "garage_door" && (s.cfg == nil || !s.cfg.GarageEnabled):
		return "the garage door is off; set GARAGE_ENABLED=true to allow it"
	}
	return ""
}

// settingsTabs lists the settings that the camera takes. A tab with none is
// absent.
func (s *Server) settingsTabs(snap camera.Snapshot, paths camcmd.Paths) []settingsTab {
	var tabs []settingsTab
	// PTZ uses the TUTK control channel, or the Lake or Gwell video session.
	ptz := snap.Info.IsPanCam() && (snap.Info.IsLakeStreamer() || protocolFor(snap.Info, snap.ForceWebRTC) == "tutk" || paths.Gwell && protocolOf(snap) == "gwell")
	for _, group := range camcmd.Groups {
		tab := settingsTab{Name: group, Device: group == camcmd.Device, PTZ: ptz && group == camcmd.Pan}
		for _, ctl := range camcmd.Controls {
			if ctl.Group != group || !paths.Has(ctl.Property) || s.blockedSetting(ctl.Property) != "" {
				continue
			}
			ctl.Options = paths.Options(ctl)
			tab.Controls = append(tab.Controls, settingsControl{ctl, ctl.Reported && paths.TUTK})
		}
		if len(tab.Controls) > 0 || tab.Device || tab.PTZ {
			tabs = append(tabs, tab)
		}
	}
	return tabs
}
