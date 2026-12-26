package main

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/hacore"
	"github.com/IDisposable/docker-wyze-bridge/internal/mqtt"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/rs/zerolog/log"
)

// newHAStreamCameras returns the HA stream camera manager, or nil when
// HA_STREAM_CAMERAS is off or the bridge is not an add-on.
func newHAStreamCameras(cfg *config.Config, state *wyzeapi.StateFile, apiClient *wyzeapi.Client) *hacore.StreamCameras {
	if !cfg.HAStreamCameras {
		return nil
	}
	l := log.With().Str("c", "hacore").Logger()
	token := os.Getenv("SUPERVISOR_TOKEN")
	if !cfg.HAAddon || token == "" {
		l.Warn().Msg("HA_STREAM_CAMERAS needs the Home Assistant add-on; ignored")
		return nil
	}
	base, err := haRTSPBase(cfg)
	if err != nil {
		l.Error().Err(err).Msg("HA stream cameras off")
		return nil
	}
	client := &hacore.Client{BaseURL: "http://supervisor/core", Token: token}
	return hacore.NewStreamCameras(client, base, state.HAStreamCameras, func(m map[string]string) {
		state.SetHAStreamCameras(m)
		persistState(state, apiClient, cfg.StateDir)
	}, l)
}

// haRTSPBase is go2rtc's RTSP address as HA Core reaches it, with the
// RTSP user when go2rtc asks for one. HA Core and the add-on share the
// host network, so 127.0.0.1 works for the bundled go2rtc.
func haRTSPBase(cfg *config.Config) (*url.URL, error) {
	host, port, err := go2rtcRTSPTarget(cfg)
	if err != nil {
		return nil, err
	}
	u := &url.URL{Scheme: "rtsp", Host: net.JoinHostPort(host, strconv.Itoa(port)), Path: "/"}
	if user, pass := go2rtcmgr.RTSPCreds(go2rtcmgr.ParseStreamAuth(cfg.StreamAuth)); user != "" {
		u.User = url.UserPassword(user, pass)
	}
	return u, nil
}

// ensureHAStreamCamera makes cam's HA stream camera when it streams, and one
// for each lens.
func ensureHAStreamCamera(ctx context.Context, m *hacore.StreamCameras, camMgr *camera.Manager, cam *camera.Camera, newState camera.State) {
	if m == nil || newState != camera.StateStreaming {
		return
	}
	info := cam.GetInfo()
	m.Ensure(ctx, hacore.Camera{
		MAC:      info.MAC,
		Name:     cam.Name(),
		Nickname: info.Nickname,
		EntityID: mqtt.EntityID("camera", "wyze_"+info.MAC+"_live"),
		Source:   "wyze_" + info.MAC,
	})
	for _, l := range camMgr.Lenses(cam) {
		id := mqtt.LensID(info.MAC, l)
		m.Ensure(ctx, hacore.Camera{
			MAC:      id,
			Name:     l.Stream,
			Nickname: info.Nickname,
			Suffix:   l.Suffix,
			EntityID: mqtt.EntityID("camera", "wyze_"+id+"_live"),
			Source:   "wyze_" + id,
		})
	}
}

// go2rtcRTSPTarget is go2rtc's RTSP server: loopback for the embedded
// go2rtc, or the GO2RTC_URL host for an external one, at
// GO2RTC_RTSP_PORT either way.
func go2rtcRTSPTarget(cfg *config.Config) (string, int, error) {
	port := cfg.Go2RTCRTSPPort
	if port == 0 {
		port = 8554
	}
	if cfg.Go2RTCURL == "" {
		return "127.0.0.1", port, nil
	}
	u, err := url.Parse(strings.TrimSpace(cfg.Go2RTCURL))
	if err != nil {
		return "", 0, fmt.Errorf("parse GO2RTC_URL: %w", err)
	}
	if u.Hostname() == "" {
		return "", 0, fmt.Errorf("GO2RTC_URL %q has no host", cfg.Go2RTCURL)
	}
	return u.Hostname(), port, nil
}
