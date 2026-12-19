package main

import (
	"context"
	"net"
	"net/url"
	"os"
	"strconv"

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
	host, port, err := gwellRTSPTarget(cfg)
	if err != nil {
		return nil, err
	}
	u := &url.URL{Scheme: "rtsp", Host: net.JoinHostPort(host, strconv.Itoa(port)), Path: "/"}
	if user, pass := go2rtcmgr.RTSPCreds(go2rtcmgr.ParseStreamAuth(cfg.StreamAuth)); user != "" {
		u.User = url.UserPassword(user, pass)
	}
	return u, nil
}

// ensureHAStreamCamera makes cam's HA stream camera when it streams.
func ensureHAStreamCamera(ctx context.Context, m *hacore.StreamCameras, cam *camera.Camera, newState camera.State) {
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
}
