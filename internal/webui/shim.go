package webui

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/shimkey"
)

// MarsTokenMinter mints Gwell-specific credentials for a camera by
// calling Wyze's cloud /plugin/mars/v2/regist_gw_user/<deviceID>
// endpoint. Injected at startup (see Server.SetMarsMinter) so the
// webui package stays independent of internal/wyzeapi. A nil minter
// makes the CameraToken endpoint return 503 — useful during bring-up
// before Mars signing is ported.
type MarsTokenMinter interface {
	MarsRegisterGWUser(ctx context.Context, deviceID string) (accessID, accessToken string, err error)
}

// SetMarsMinter attaches the Wyze Mars credential minter used by the
// wyze-shim's CameraToken endpoint. Called from main.go after the
// wyzeapi.Client is constructed.
func (s *Server) SetMarsMinter(m MarsTokenMinter) {
	s.mars = m
}

// Shim endpoints live under /internal/wyze/Camera/* and re-expose our
// bridge's state in the shape the gwell-proxy subprocess expects
// (matches wlatic/hacky-wyze-gwell's Python wyze-api wire format so
// the upstream proxy can be ported verbatim). registerRoutes wraps every
// handler in requireShimKey.

// handleShimCameraList returns the list of Gwell camera IDs the bridge
// currently knows about. Uses the camera MAC as the canonical Wyze
// device_id since that's what Wyze's Mars endpoint keys on.
//
//	GET /internal/wyze/Camera/CameraList  ->  ["AABBCCDDEEFF", ...]
func (s *Server) handleShimCameraList(w http.ResponseWriter, r *http.Request) {
	ids := make([]string, 0)
	// Diagnostic: log every camera's model + IsGwell verdict on the
	// first few polls. Pre-answer the question "why does the shim
	// return empty even though I have a Gwell camera" — without
	// this the only way to debug is to run the bridge under a
	// debugger.
	all := s.camMgr.Cameras()
	for _, cam := range all {
		// gwell-proxy handles only Gwell cameras that use Gwell P2P for
		// media, not one that streams over WebRTC (AN_RDB1, or is_webrtc in
		// MODEL_OVERRIDES).
		info := cam.GetInfo()
		if info.IsGwell() && !info.IsWebRTCStreamer() {
			ids = append(ids, info.MAC)
		}
	}
	s.log.Debug().
		Int("total_cameras", len(all)).
		Int("gwell_cameras", len(ids)).
		Msg("shim CameraList")
	if len(all) > 0 && len(ids) == 0 {
		// Spell out WHY every camera was excluded. Common cause:
		// Wyze ships a new model code that isn't in our gwellModels
		// map yet.
		for _, cam := range all {
			info := cam.GetInfo()
			s.log.Debug().
				Str("cam", cam.Name()).
				Str("model", info.Model).
				Bool("is_gwell", info.IsGwell()).
				Msg("shim CameraList: skipped (not Gwell)")
		}
	}
	writeJSON(w, ids)
}

// handleShimDeviceInfo returns the per-camera metadata the Gwell
// handshake needs: the RTSP stream path (go2rtc's stream name,
// typically the normalized camera name) and the LAN IP. An empty LAN IP
// is resolved before the reply, bounded by shimLanResolveTimeout; it
// stays empty only when the camera is not found on the LAN.
//
//	GET /internal/wyze/Camera/DeviceInfo?deviceId=<MAC>
//	   -> {"cameraId":"AABBCCDDEEFF","streamName":"front_door","lanIp":"10.0.0.42"}
func (s *Server) handleShimDeviceInfo(w http.ResponseWriter, r *http.Request) {
	id := strings.ToUpper(r.URL.Query().Get("deviceId"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "deviceId required")
		return
	}
	cam := s.findGwellCameraByMAC(id)
	if cam == nil {
		writeJSONError(w, http.StatusNotFound, "no Gwell camera "+id)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), shimLanResolveTimeout)
	defer cancel()
	lanIP := s.camMgr.EnsureLanIP(ctx, cam)
	writeJSON(w, map[string]string{
		"cameraId":   cam.GetInfo().MAC,
		"streamName": cam.Name(),
		"lanIp":      lanIP,
	})
}

// shimLanResolveTimeout covers the resolver's sweep (about 5 s on a
// /22). gwell-proxy's HTTP client allows longer.
const shimLanResolveTimeout = 8 * time.Second

// handleShimCameraToken mints a fresh Gwell-scoped accessId/accessToken
// for the given camera via the Wyze Mars endpoint. Returns 503 when the
// Mars minter is not yet attached (expected during bring-up before
// wyzeapi.MarsRegisterGWUser ports), 502 when the upstream call fails.
//
//	GET /internal/wyze/Camera/CameraToken?deviceId=<MAC>
//	   -> {"accessId":"123456","accessToken":"<128 hex chars>"}
func (s *Server) handleShimCameraToken(w http.ResponseWriter, r *http.Request) {
	if s.mars == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "mars token minter not wired")
		return
	}
	id := strings.ToUpper(r.URL.Query().Get("deviceId"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "deviceId required")
		return
	}
	if s.findGwellCameraByMAC(id) == nil {
		writeJSONError(w, http.StatusNotFound, "no Gwell camera "+id)
		return
	}
	accessID, accessToken, err := s.mars.MarsRegisterGWUser(r.Context(), id)
	if err != nil {
		s.log.Warn().Err(err).Str("cam", id).Msg("mars token mint failed")
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, map[string]string{
		"accessId":    accessID,
		"accessToken": accessToken,
	})
}

// findGwellCameraByMAC returns the camera matching the given
// uppercase MAC, or nil if no Gwell camera has that MAC. A camera that
// takes Gwell settings counts.
func (s *Server) findGwellCameraByMAC(mac string) *camera.Camera {
	for _, cam := range s.camMgr.Cameras() {
		info := cam.GetInfo()
		if (info.IsGwell() || info.GwellLenses() > 0) && strings.EqualFold(info.MAC, mac) {
			return cam
		}
	}
	return nil
}

// proxyHeaders are the headers that a reverse proxy adds.
var proxyHeaders = []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "Forwarded", "Via"}

// requireLoopback answers 404 to each request that did not start on this host.
// The answers hold credentials, and these routes have no login. The peer
// address alone is not enough: a reverse proxy on this host connects from
// loopback too.
func requireLoopback(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.RemoteAddr) || !isLoopbackHost(r.Host) {
			http.NotFound(w, r)
			return
		}
		for _, name := range proxyHeaders {
			if r.Header.Get(name) != "" {
				http.NotFound(w, r)
				return
			}
		}
		h(w, r)
	}
}

// isLoopbackHost says whether host, with or without a port, is this host.
func isLoopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = strings.Trim(hostport, "[]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// requireShimKey is requireLoopback for the routes of gwell-proxy, and needs
// the key too. A proxy that adds no header passes requireLoopback.
func (s *Server) requireShimKey(h http.HandlerFunc) http.HandlerFunc {
	return requireLoopback(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(shimkey.Header)), []byte(s.shimKey)) != 1 {
			writeJSONError(w, http.StatusForbidden, "only gwell-proxy can use this")
			return
		}
		h(w, r)
	})
}

// ShimKey is the key of this run for gwell-proxy.
func (s *Server) ShimKey() string { return s.shimKey }
