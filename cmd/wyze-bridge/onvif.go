package main

import (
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
	"github.com/IDisposable/docker-wyze-bridge/internal/onvif"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// setupONVIF starts the per-camera ONVIF devices when ONVIF_ENABLED is
// on. Pan/tilt goes through go2rtc's Wyze control endpoints, like the
// WebUI and MQTT.
func setupONVIF(ctx context.Context, cfg *config.Config, camMgr *camera.Manager, go2rtcAPI *go2rtcmgr.APIClient) *onvif.Server {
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
		OwnPort: cfg.CamONVIFPort,
		Cameras: func() []onvif.Camera { return onvifCameras(camMgr) },
		Version: Version,
	}, onvifLog)

	ctl := wyzectl.NewClient(ctlBase, onvifLog)
	ctl.SetBasicAuth(go2rtcAPI.BasicAuthCreds())
	srv.SetPTZ(ctl)

	onvifLog.Info().
		Int("port", cfg.ONVIFPort).
		Bool("discovery", cfg.ONVIFDiscovery).
		Bool("auth", user != "").
		Msg("ONVIF server on: one device per camera at /onvif/<cam_name>/device_service")
	safe.Go("onvif", func() { srv.Run(ctx, 15*time.Second) })
	return srv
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

func onvifCameras(camMgr *camera.Manager) []onvif.Camera {
	cams := camMgr.Cameras()
	out := make([]onvif.Camera, 0, len(cams))
	for _, c := range cams {
		info := c.GetInfo()
		tutk := c.UsesTUTK()
		out = append(out, onvif.Camera{
			Name:      c.Name(),
			Nickname:  info.Nickname,
			Model:     info.Model,
			ModelName: info.ModelName(),
			MAC:       info.MAC,
			Firmware:  info.FWVersion,
			PTZ:       info.IsPanCam() && tutk,
			SD:        strings.EqualFold(c.GetQuality(), "sd"),
		})
	}
	return out
}
