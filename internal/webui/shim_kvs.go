package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// KVSStreamProvider mints the Wyze WebRTC signaling URL + ICE servers
// for a specific camera via /v4/camera/get_streams. Injected at startup
// so this package stays independent of internal/wyzeapi.
type KVSStreamProvider interface {
	GetCameraStream(ctx context.Context, mac, model string) (signalingURL string, iceServers []KVSIceServer, authToken string, err error)
}

// KVSIceServer matches the shape go2rtc's UnmarshalICEServers reads.
// The JSON key is "urls" (string or array). "url" is ignored, and
// go2rtc then gathers host candidates only.
type KVSIceServer struct {
	URL        string `json:"urls"`
	Username   string `json:"username"`
	Credential string `json:"credential"`
}

// SetKVSProvider attaches the Wyze get_streams provider.
func (s *Server) SetKVSProvider(p KVSStreamProvider) {
	s.kvs = p
}

// handleShimKVSSignaling is the one-shot bootstrap go2rtc's #format=wyze
// source fetches when it's about to dial Wyze's KVS signaling server.
// The go2rtc YAML contains: webrtc:http://<loopback>/internal/wyze/webrtc/<cam>#format=wyze
// and go2rtc expects JSON back shaped like:
//
//	{"ClientId":"<phone_id>","cam":"<name>","result":"ok",
//	 "servers":[{"urls":...,"username":...,"credential":...}],
//	 "signalingUrl":"wss://wyze-mars-webcsrv.wyzecam.com?token=..."}
//
// It serves any camera with a MAC and a model, not only one the bridge
// streams over WebRTC, so a temporary go2rtc stream can try WebRTC on a
// TUTK camera. Errors are JSON too: go2rtc decodes the body before it
// looks at the status.
//
// ClientId's capital I matters — that's what go2rtc's wyzeKVS struct
// tag wants. go2rtc handles everything downstream (WSS dial, SDP
// negotiation, track fanout).
func (s *Server) handleShimKVSSignaling(w http.ResponseWriter, r *http.Request) {
	if s.kvs == nil {
		shimError(w, http.StatusServiceUnavailable, "kvs provider not wired")
		return
	}
	streamID := strings.TrimPrefix(r.URL.Path, "/internal/wyze/webrtc/")
	streamID = strings.TrimSpace(streamID)
	if streamID == "" || strings.Contains(streamID, "/") {
		shimError(w, http.StatusBadRequest, "streamID required")
		return
	}

	cam := s.camMgr.GetCamera(streamID)
	if cam == nil {
		shimError(w, http.StatusNotFound, "camera not found: "+streamID)
		return
	}
	info := cam.GetInfo()
	if info.MAC == "" || info.Model == "" {
		shimError(w, http.StatusNotFound, "camera has no MAC or model: "+streamID)
		return
	}
	if !cam.UsesWebRTC() {
		s.log.Debug().Str("cam", streamID).Str("model", info.Model).Msg("WebRTC signaling for a camera the bridge does not stream over WebRTC")
	}

	signalingURL, iceServers, _, err := s.kvs.GetCameraStream(r.Context(), info.MAC, info.Model)
	if err != nil {
		s.log.Warn().Err(err).Str("cam", streamID).Msg("kvs get_streams failed")
		shimError(w, http.StatusBadGateway, err.Error())
		return
	}

	// ClientId is the Wyze account's phone_id — matches what the app
	// uses as recipientClientId when initiating its own WebRTC session.
	clientID := ""
	if s.authPhoneID != nil {
		clientID = s.authPhoneID()
	}

	payload := map[string]any{
		"ClientId":     clientID,
		"cam":          streamID,
		"result":       "ok",
		"servers":      iceServers,
		"signalingUrl": signalingURL,
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

// shimError answers go2rtc with a JSON body: it decodes the body before
// it checks the status, and shows "result" when it is not "ok".
func shimError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"result": msg})
}
