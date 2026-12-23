package webui

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/lake"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// LakeProvider gets the Agora session and tokens of a camera from Wyze.
type LakeProvider interface {
	GetLakeSession(ctx context.Context, mac, model string) (*wyzeapi.LakeSession, error)
	RenewLakeToken(ctx context.Context, mac, model string, uid int) (string, error)
}

// lakeSession is the part of lake.Session the shim uses.
type lakeSession interface {
	lake.Actor
	Run(ctx context.Context) error
	Close()
}

type lakeOpener func(ctx context.Context, params *wyzeapi.LakeSession, sdp string, renew lake.Renewer, log zerolog.Logger) (lakeSession, string, error)

func openLake(ctx context.Context, params *wyzeapi.LakeSession, sdp string, renew lake.Renewer, log zerolog.Logger) (lakeSession, string, error) {
	return lake.Open(ctx, params, sdp, renew, log)
}

const (
	lakeOfferTimeout = 15 * time.Second
	lakeWriteTimeout = 5 * time.Second
	lakeReadLimit    = 1 << 16
)

// lakeMessage is a go2rtc websocket message.
type lakeMessage struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// handleShimLakeSignaling is the signaling server of go2rtc's #format=lake
// source: go2rtc sends its WebRTC offer, and gets the answer of the Agora
// gateway or an error. The media goes from the gateway straight to go2rtc.
//
// The websocket is the life of the stream. When go2rtc closes it, the camera's
// Agora session ends; when the session ends, the shim closes it and go2rtc
// connects again if it still has a viewer.
//
// As the KVS shim, it serves any camera with a MAC and a model, so a
// temporary go2rtc stream can try Lake on another camera.
func (s *Server) handleShimLakeSignaling(w http.ResponseWriter, r *http.Request) {
	if s.lake == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "lake provider not wired")
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/internal/wyze/lake/")
	cam := s.camMgr.GetCamera(name)
	if cam == nil {
		writeJSONError(w, http.StatusNotFound, "camera not found: "+name)
		return
	}
	info := cam.GetInfo()
	if info.MAC == "" || info.Model == "" {
		writeJSONError(w, http.StatusNotFound, "camera has no MAC or model: "+name)
		return
	}

	// go2rtc sends no Origin. A browser on this host does.
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(lakeReadLimit)
	log := s.log.With().Str("cam", name).Logger()

	var offer lakeMessage
	_ = conn.SetReadDeadline(time.Now().Add(lakeOfferTimeout))
	if err := conn.ReadJSON(&offer); err != nil || offer.Type != "webrtc/offer" {
		log.Warn().Err(err).Str("type", offer.Type).Msg("lake: no WebRTC offer from go2rtc")
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	ctx, cancel := context.WithCancel(s.rootCtx)
	defer cancel()
	safe.Go(safe.Name{"lake signaling", name}, func() {
		defer cancel()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})

	reply := func(kind, value string) error {
		_ = conn.SetWriteDeadline(time.Now().Add(lakeWriteTimeout))
		return conn.WriteJSON(lakeMessage{Type: kind, Value: value})
	}

	session, answer, err := s.startLake(ctx, info, cam.GetAudioOn(), offer.Value, log)
	if err != nil {
		if ctx.Err() != nil {
			log.Debug().Err(err).Msg("lake: go2rtc left before the camera connected")
			return
		}
		log.Warn().Err(err).Msg("lake: connect failed")
		_ = reply("error", err.Error())
		return
	}
	defer session.Close()
	if err := reply("webrtc/answer", answer); err != nil {
		log.Debug().Err(err).Msg("lake: go2rtc left before the answer")
		return
	}

	defer s.lakeRemote.Attach(name, session)()
	start := time.Now()
	log.Info().Msg("lake: session started")
	err = session.Run(ctx)
	ended := log.Info()
	if ctx.Err() == nil {
		ended = log.Warn().Err(err)
	}
	ended.Dur("duration", time.Since(start)).Msg("lake: session ended")
}

func (s *Server) startLake(ctx context.Context, info wyzeapi.CameraInfo, audio bool, offer string, log zerolog.Logger) (lakeSession, string, error) {
	params, err := s.lake.GetLakeSession(ctx, info.MAC, info.Model)
	if err != nil {
		return nil, "", err
	}
	params.Audio = audio
	renew := func(ctx context.Context, uid int) (string, error) {
		return s.lake.RenewLakeToken(ctx, info.MAC, info.Model, uid)
	}
	return s.openLake(ctx, params, offer, renew, log)
}
