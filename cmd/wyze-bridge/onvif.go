package main

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/gwellctl"
	"github.com/IDisposable/docker-wyze-bridge/internal/lake"
	"github.com/IDisposable/docker-wyze-bridge/internal/onvif"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// setupONVIF starts the per-camera ONVIF devices when ONVIF_ENABLED is
// on. Pan/tilt goes the same way as in the WebUI and MQTT.
func setupONVIF(ctx context.Context, cfg *config.Config, state *wyzeapi.StateFile, apiClient *wyzeapi.Client, camMgr *camera.Manager, go2rtcAPI *go2rtcmgr.APIClient, lakeRemote *lake.Remote) *onvif.Server {
	if !cfg.ONVIFEnabled {
		return nil
	}
	onvifLog := log.With().Str("c", "onvif").Logger()
	user, pass := onvifCreds(cfg)

	apiPort := cfg.Go2RTCAPIPort
	if apiPort == 0 {
		apiPort = 1984
	}
	rtspPort := cfg.Go2RTCRTSPPort
	if rtspPort == 0 {
		rtspPort = 8554
	}
	ctlBase := fmt.Sprintf("http://127.0.0.1:%d", apiPort)
	var rtspHost string
	snapshotBase := func(host string) string { return "http://" + net.JoinHostPort(host, strconv.Itoa(apiPort)) }
	if cfg.Go2RTCURL != "" {
		ext := strings.TrimRight(cfg.Go2RTCURL, "/")
		ctlBase = ext
		snapshotBase = func(string) string { return ext }
		if u, err := url.Parse(ext); err == nil {
			rtspHost = u.Hostname()
		}
	}

	rtspUser, rtspPass := onvifRTSPCreds(cfg, user, pass)
	reserved := bridgePorts(cfg)
	for cam, o := range cfg.CamOverrides {
		if o.ONVIFPort == nil {
			continue
		}
		if service, ok := reserved[*o.ONVIFPort]; ok {
			onvifLog.Warn().Str("cam", cam).Int("port", *o.ONVIFPort).Str("used_by", service).
				Msg("ONVIF_PORT_<CAM> is a port of the bridge itself; ignored")
		}
	}
	srv := onvif.New(onvif.Config{
		Port:      cfg.ONVIFPort,
		Discovery: cfg.ONVIFDiscovery,
		Username:  user,
		Password:  pass,
		HostIP:    cfg.BridgeIP,
		RTSPHost:  rtspHost,
		RTSPPort:  rtspPort,
		RTSPUser:  rtspUser,
		RTSPPass:  rtspPass,
		SnapshotURI: func(host, stream string) string {
			return snapshotBase(host) + "/api/frame.jpeg?src=" + url.QueryEscape(stream)
		},
		OwnPort:     cfg.CamONVIFPort,
		CameraPorts: cfg.ONVIFCameraPorts,
		SavedPorts:  state.ONVIFPorts,
		SavePorts: func(ports map[string]int) {
			state.SetONVIFPorts(ports)
			persistState(state, apiClient, cfg.StateDir)
		},
		Reserved: reserved,
		Cameras:  func() []onvif.Camera { return onvifCameras(cfg, camMgr) },
		Version:  Version,
	}, onvifLog)

	ctl := wyzectl.NewClient(ctlBase, onvifLog)
	ctl.SetBasicAuth(go2rtcAPI.BasicAuthCreds())
	ctl.SetStreams(camMgr.ControlStream)
	ctl.SetInvert(camMgr.PTZInverter())
	router := ptzRouter{
		tutk:  ctl,
		lake:  lakeRemote,
		gwell: gwellctl.New(cfg.GwellProxyPort(), apiClient.GetWaypoints),
		info: func(name string) (wyzeapi.CameraInfo, bool) {
			cam := camMgr.GetCamera(name)
			if cam == nil {
				return wyzeapi.CameraInfo{}, false
			}
			return cam.GetInfo(), cfg.GwellEnabled && cam.UsesGwell()
		},
	}
	srv.SetPTZ(router)

	onvifLog.Info().
		Int("port", cfg.ONVIFPort).
		Bool("camera_ports", cfg.ONVIFCameraPorts).
		Bool("discovery", cfg.ONVIFDiscovery).
		Bool("auth", user != "").
		Msg("ONVIF server on: one device per camera at /onvif/<cam_name>/device_service")
	safe.Go("onvif", func() { srv.Run(ctx, 15*time.Second) })
	return srv
}

// bridgePorts names the TCP ports of the bridge and its sidecars. An
// external go2rtc has its ports on another host.
func bridgePorts(cfg *config.Config) map[int]string {
	ports := map[int]string{cfg.BridgePort: "the WebUI"}
	if cfg.GwellEnabled {
		ports[cfg.GwellProxyPort()] = "gwell-proxy"
	}
	if cfg.Go2RTCURL == "" {
		ports[cmp.Or(cfg.Go2RTCAPIPort, 1984)] = "the go2rtc API"
		ports[cmp.Or(cfg.Go2RTCRTSPPort, 8554)] = "RTSP"
		ports[cmp.Or(cfg.Go2RTCWebRTCPort, 8889)] = "WebRTC"
	}
	return ports
}

// ptzRouter sends a pan/tilt command to go2rtc for a TUTK camera, or to the
// live session of a Lake or Gwell camera. Those two have no position in
// degrees.
type ptzRouter struct {
	tutk        onvif.PTZ
	lake, gwell liveMover
	// info also says whether the camera streams over Gwell.
	info func(cam string) (info wyzeapi.CameraInfo, gwell bool)
}

// liveMover turns a camera through its live session. id is the camera name
// for Lake and the MAC for Gwell.
type liveMover interface {
	RotateByAction(ctx context.Context, id string, dir wyzectl.RotationDirection, speed uint8) error
	Step(ctx context.Context, id string, dir wyzectl.RotationDirection, deg int) error
	Home(ctx context.Context, id string, info wyzeapi.CameraInfo) error
}

// live gives the mover of a Lake or Gwell camera, or nil.
func (p ptzRouter) live(cam string) (m liveMover, id string, info wyzeapi.CameraInfo) {
	info, gwell := p.info(cam)
	switch {
	case info.IsLakeStreamer():
		return p.lake, cam, info
	case gwell:
		return p.gwell, info.MAC, info
	}
	return nil, "", info
}

// noPosition says whether cam turns through its live session.
func (p ptzRouter) noPosition(cam string) bool {
	m, _, _ := p.live(cam)
	return m != nil
}

func (p ptzRouter) RotateByAction(ctx context.Context, cam string, dir wyzectl.RotationDirection, speed uint8) error {
	if m, id, _ := p.live(cam); m != nil {
		return m.RotateByAction(ctx, id, dir, speed)
	}
	return p.tutk.RotateByAction(ctx, cam, dir, speed)
}

func (p ptzRouter) Step(ctx context.Context, cam string, dir wyzectl.RotationDirection, deg int) error {
	if m, id, _ := p.live(cam); m != nil {
		return m.Step(ctx, id, dir, deg)
	}
	return p.tutk.Step(ctx, cam, dir, deg)
}

func (p ptzRouter) PTZSwap(ctx context.Context, cam string) wyzectl.Swap {
	if p.noPosition(cam) {
		return wyzectl.Swap{}
	}
	return p.tutk.PTZSwap(ctx, cam)
}

func (p ptzRouter) SetPTZPosition(ctx context.Context, cam string, vertical uint8, horizontal uint16) error {
	if p.noPosition(cam) {
		return wyzectl.ErrNoPosition
	}
	return p.tutk.SetPTZPosition(ctx, cam, vertical, horizontal)
}

func (p ptzRouter) GetPTZPosition(ctx context.Context, cam string) (wyzectl.PTZPosition, error) {
	if p.noPosition(cam) {
		return wyzectl.PTZPosition{}, wyzectl.ErrNoPosition
	}
	return p.tutk.GetPTZPosition(ctx, cam)
}

func (p ptzRouter) ResetRotation(ctx context.Context, cam string) error {
	if m, id, info := p.live(cam); m != nil {
		return m.Home(ctx, id, info)
	}
	return p.tutk.ResetRotation(ctx, cam)
}

// onvifCreds picks the ONVIF user: ONVIF_USERNAME, else the STREAM_AUTH
// user (clients use the ONVIF user for RTSP too), else the WebUI user.
func onvifCreds(cfg *config.Config) (string, string) {
	if cfg.ONVIFUsername != "" {
		return cfg.ONVIFUsername, cfg.ONVIFPassword
	}
	entries := go2rtcmgr.ParseStreamAuth(cfg.StreamAuth)
	for _, e := range entries {
		if e.Username != "" && e.Password != "" && len(e.Cameras) == 0 {
			return e.Username, e.Password
		}
	}
	for _, e := range entries {
		if e.Username != "" && e.Password != "" {
			return e.Username, e.Password
		}
	}
	if cfg.BridgeAuth && cfg.BridgePassword != "" {
		return cfg.BridgeUsername, cfg.BridgePassword
	}
	return "", ""
}

// onvifRTSPCreds returns the credentials for the ONVIF stream URI: the
// RTSP user, only when go2rtc's RTSP asks for one and it is also the
// ONVIF user. An external go2rtc has its own auth.
func onvifRTSPCreds(cfg *config.Config, onvifUser, onvifPass string) (string, string) {
	if cfg.Go2RTCURL != "" || onvifUser == "" {
		return "", ""
	}
	u, p := go2rtcmgr.RTSPCreds(go2rtcmgr.ParseStreamAuth(cfg.StreamAuth))
	if u == "" || u != onvifUser || p != onvifPass {
		return "", ""
	}
	return u, p
}

// onvifAudio is the sound that ONVIF announces for a camera. Until the first
// connection shows the codec, it is AAC for a Gwell camera and G.711 for others.
func onvifAudio(c *camera.Camera) onvif.Audio {
	if !c.GetAudioOn() {
		return onvif.Audio{}
	}
	codec, known := c.AudioCodec()
	if !known {
		codec = "PCMU/8000/1"
		if c.UsesGwell() {
			codec = "MPEG4-GENERIC/16000"
		}
	}
	return onvif.ParseAudio(codec)
}

// onvifCameras lists one device for each camera, and one more for each
// substream and for each lens: some NVRs, such as UniFi Protect, do not let
// the user select a stream of a device.
func onvifCameras(cfg *config.Config, camMgr *camera.Manager) []onvif.Camera {
	cams := camMgr.Cameras()
	out := make([]onvif.Camera, 0, len(cams))
	for _, c := range cams {
		info := c.GetInfo()
		tutk := c.UsesTUTK()
		cam := onvif.Camera{
			Name:      c.Name(),
			Nickname:  info.Nickname,
			Model:     info.Model,
			ModelName: info.ModelName(),
			MAC:       info.MAC,
			Firmware:  info.FWVersion,
			PTZ:       info.IsPanCam() && (tutk || info.IsLakeStreamer() || cfg.GwellEnabled && c.UsesGwell()),
			SD:        strings.EqualFold(c.GetQuality(), "sd"),
			Audio:     onvifAudio(c),
		}
		out = append(out, cam)
		for _, l := range camMgr.Lenses(c) {
			lens := cam
			lens.Name, lens.Nickname = l.Stream, l.Nickname
			lens.MAC = onvif.LensMAC(cam.MAC, l.Number)
			lens.PTZName = cam.Name
			out = append(out, lens)
		}
		if !camMgr.HasSubstream(cam.Name) {
			continue
		}
		sub := cam
		sub.Name += go2rtcmgr.SubstreamSuffix
		sub.Nickname += " (sub)"
		sub.MAC = onvif.SubMAC(cam.MAC)
		width, full := cfg.CamSubstreamWidth(cam.Name), cfg.CamFullSubstream(cam.Name)
		sub.SD, sub.Width = cam.SD || !full, width
		// Pan/tilt needs the main session. The SD channel of a TUTK camera
		// does not open it.
		sub.PTZ = cam.PTZ && (width > 0 || full || !tutk)
		sub.PTZName = cam.Name
		out = append(out, sub)
	}
	return out
}
