package lake

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

const (
	dialTimeout  = 8 * time.Second
	writeTimeout = 5 * time.Second
	readTimeout  = 45 * time.Second
	readLimit    = 1 << 20

	pingInterval = 3 * time.Second

	renewAfter   = wyzeapi.LakeTokenLifetime * 2 / 3
	renewTimeout = 20 * time.Second

	// minViewerUID is the lowest uid of a viewer. The camera's own uids are
	// much lower.
	minViewerUID = 10000
)

var (
	// joinTimeout limits how long one gateway server has to bring the
	// camera's video. A battery camera wakes up in that time.
	joinTimeout = 20 * time.Second
	// audioTimeout is the wait for the camera's audio after its video. The
	// SDP answer must have the audio SSRC, so later audio is lost.
	audioTimeout = 2 * time.Second
	// The camera publishes only while a viewer repeats the check-user action.
	// Each repeat also asks for the top resolution: the camera can go back to
	// a low one at any time.
	controlInterval = 12 * time.Second
)

var (
	errPublisherLeft = errors.New("the camera left the channel")
	errGatewayEnded  = errors.New("the gateway ended the session")
	errClosed        = errors.New("the session is closed")
)

// Renewer gets a new Agora token for a receiver uid.
type Renewer func(ctx context.Context, uid int) (token string, err error)

// Session is one receiver in a camera's Agora channel.
type Session struct {
	log    zerolog.Logger
	params *wyzeapi.LakeSession
	renew  Renewer
	conn   *websocket.Conn
	seal   *sealer // nil when the camera takes plain commands
	start  time.Time

	in     chan inbound  // what read got from the gateway
	closed chan struct{} // closed by Close
	close  sync.Once

	// Only the join writes these. audioSSRC is 0 with no audio.
	videoUID, videoSSRC, audioSSRC int64

	mu      sync.Mutex // guards writes to conn, seal, renewID and tid
	renewID string
	tid     int // of the last action
}

// inbound is one gateway message, or the error that ended the reads.
type inbound struct {
	message
	err error
}

// Open joins the camera's channel for the SDP offer of a WebRTC receiver and
// returns the SDP answer. The gateway sends the media straight to the
// receiver, for as long as Run runs.
func Open(ctx context.Context, params *wyzeapi.LakeSession, sdp string, renew Renewer, log zerolog.Logger) (*Session, string, error) {
	o, err := parseOffer(sdp)
	if err != nil {
		return nil, "", err
	}
	edges, err := findEdges(ctx, params)
	if err != nil {
		return nil, "", err
	}
	var errs []error
	for _, e := range edges {
		s, answer, err := join(ctx, params, o, e, renew, log)
		if err == nil {
			return s, answer, nil
		}
		if ctx.Err() != nil {
			return nil, "", errors.Join(ctx.Err(), err)
		}
		log.Debug().Err(err).Str("gateway", e.url).Msg("lake: join failed")
		errs = append(errs, err)
	}
	return nil, "", errors.Join(errs...)
}

func join(ctx context.Context, params *wyzeapi.LakeSession, o *offer, e edge, renew Renewer, log zerolog.Logger) (_ *Session, answer string, err error) {
	ctx, cancel := context.WithTimeout(ctx, joinTimeout)
	defer cancel()

	key, err := wrapKey(params.Key)
	if err != nil {
		return nil, "", err
	}
	s := &Session{
		log: log, params: params, renew: renew, start: time.Now(),
		in: make(chan inbound), closed: make(chan struct{}),
	}
	if params.Sealed {
		if s.seal, err = newSealer(params); err != nil {
			return nil, "", err
		}
	}

	dialer := websocket.Dialer{HandshakeTimeout: dialTimeout}
	if s.conn, _, err = dialer.DialContext(ctx, e.url, nil); err != nil {
		return nil, "", fmt.Errorf("gateway: %w", err)
	}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	// Closing the socket is what ends a read.
	defer context.AfterFunc(ctx, s.Close)()
	s.conn.SetReadLimit(readLimit)
	safe.Go("lake session read", s.read, s.Close)

	if err = s.send("join_v3", s.joinMessage(o, e, key)); err != nil {
		return nil, "", err
	}
	ortc, video, audio, err := s.awaitMedia(ctx)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("no video before the timeout (joined: %t)", ortc != nil)
		}
		return nil, "", err
	}
	s.videoUID, s.videoSSRC = num(video["uid"]), num(video["ssrcId"])
	if audio != nil {
		s.audioSSRC = num(audio["ssrcId"])
		if err = s.subscribe("audio", audio); err != nil {
			return nil, "", err
		}
	}
	log.Debug().Bool("audio", audio != nil).Bool("audio_wanted", params.Audio).
		Int64("video_uid", s.videoUID).Int64("audio_uid", num(audio["uid"])).Msg("lake: joined")
	answer, err = o.answer(ortc, video, audio, e.fingerprint)
	return s, answer, err
}

// awaitMedia waits until the gateway accepted the join and the camera
// announced its video, and then a short time for its audio. audio is nil when
// the camera has none, or the session wants none.
func (s *Session) awaitMedia(ctx context.Context) (ortc, video, audio object, err error) {
	// Another viewer that talks to the camera has audio in the channel too.
	audios := map[int64]object{}
	var noAudio <-chan time.Time
	for {
		var m message
		select {
		case in := <-s.in:
			if in.err != nil {
				return ortc, nil, nil, in.err
			}
			m = in.message
		case <-s.closed:
			return ortc, nil, nil, errClosed
		case <-noAudio:
			if s.params.AudioUID != 0 {
				// The other uids are silent, and a silent track stops some
				// recorders.
				return ortc, video, nil, nil
			}
			return ortc, video, cameraAudio(audios), nil
		}
		if m.Result == "error" && video == nil {
			return ortc, nil, nil, fmt.Errorf("the gateway refused the join (code %d)", m.Code)
		}
		if o := obj(m.Body["ortc"]); m.Result == "success" && len(o) > 0 && ortc == nil {
			ortc = o
			// A camera that is in the channel but idle starts on this.
			if err := s.control(false); err != nil {
				return ortc, nil, nil, err
			}
		}
		if err := s.handleStreamNotice(m); err != nil {
			return ortc, nil, nil, err
		}
		switch {
		case isVideo(m):
			video = m.Body
		case isAudio(m):
			uid := num(m.Body["uid"])
			audios[uid] = m.Body
			s.log.Debug().Int64("uid", uid).Bool("camera", uid < minViewerUID).
				Msg("lake: an audio stream was announced")
		}
		if ortc == nil || video == nil {
			continue
		}
		if !s.params.Audio {
			return ortc, video, nil, nil
		}
		audioUID := cmp.Or(int64(s.params.AudioUID), num(video["uid"]))
		if audio = audios[audioUID]; audio != nil {
			return ortc, video, audio, nil
		}
		if noAudio == nil {
			wait := audioTimeout
			// The wait must not use up the join of a camera that woke late.
			if end, ok := ctx.Deadline(); ok {
				wait = min(wait, time.Until(end)/2)
			}
			noAudio = time.After(wait)
		}
	}
}

// cameraAudio returns the audio with the lowest camera uid, or nil. A camera
// can send its audio with another uid than its video.
func cameraAudio(audios map[int64]object) object {
	var audio object
	lowest := int64(minViewerUID)
	for uid, a := range audios {
		if uid < lowest {
			lowest, audio = uid, a
		}
	}
	return audio
}

// handleStreamNotice does what a camera that comes online needs, in the join
// and after it.
func (s *Session) handleStreamNotice(m message) error {
	switch {
	case m.Type == "on_user_online" && num(m.Body["uid"]) != int64(s.params.UID):
		return s.control(true)
	case isVideo(m):
		return s.subscribe("video", m.Body)
	case isAudio(m) && s.audioSSRC != 0 && num(m.Body["ssrcId"]) == s.audioSSRC:
		// The camera started its audio again.
		return s.subscribe("audio", m.Body)
	}
	return nil
}

// subscribe asks the gateway for a stream. codec is the video codec of the
// channel, also for audio.
func (s *Session) subscribe(kind string, stream object) error {
	return s.send("subscribe", object{
		"stream_id": stream["uid"], "stream_type": kind, "ssrcId": stream["ssrcId"],
		"mode": "rtc", "codec": gatewayCodec, "p2p_id": 1, "twcc": false, "rtx": true, "extend": "",
	})
}

func isVideo(m message) bool {
	return m.Type == "on_add_video_stream" && m.Body["video"] == true && num(m.Body["ssrcId"]) != 0
}

func isAudio(m message) bool {
	return m.Type == "on_add_audio_stream" && m.Body["audio"] == true && num(m.Body["ssrcId"]) != 0
}

// Close ends the session. Run then returns.
func (s *Session) Close() {
	s.close.Do(func() {
		close(s.closed)
		_ = s.conn.Close()
	})
}

// Run keeps the session alive until ctx ends, or the camera or the gateway
// leaves. It closes the session and returns why it ended.
func (s *Session) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer s.Close()
	defer context.AfterFunc(ctx, s.Close)()

	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	control := time.NewTicker(controlInterval)
	defer control.Stop()
	renewal := time.NewTicker(renewAfter)
	defer renewal.Stop()

	renewed := make(chan error, 1)
	renewing := false
	startRenewal := func() {
		if renewing {
			return
		}
		renewing = true
		safe.Go("lake token renewal", func() { renewed <- s.renewToken(ctx) }, cancel)
	}

	for {
		var err error
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.closed:
			return cmp.Or(ctx.Err(), errClosed)
		case in := <-s.in:
			if err = in.err; err == nil {
				err = s.handle(in.message, startRenewal)
			}
		case <-ping.C:
			err = s.send("ping", object{})
		case <-control.C:
			err = s.control(true)
		case <-renewal.C:
			startRenewal()
		case err = <-renewed:
			renewing = false
		}
		if err != nil {
			return err
		}
	}
}

// read gives the gateway's messages to the join and then to Run, until the
// socket closes.
func (s *Session) read() {
	for {
		_ = s.conn.SetReadDeadline(time.Now().Add(readTimeout))
		var in inbound
		if err := s.conn.ReadJSON(&in.message); err != nil {
			in.err = fmt.Errorf("gateway: %w", err)
		}
		select {
		case s.in <- in:
		case <-s.closed:
			return
		}
		if in.err != nil {
			return
		}
	}
}

func (s *Session) handle(m message, startRenewal func()) error {
	if m.Result == "error" {
		if s.isRenewal(m.ID) {
			return fmt.Errorf("the gateway refused the new token (code %d)", m.Code)
		}
		s.log.Debug().Int64("code", m.Code).Msg("lake: the gateway refused a request")
	}
	switch m.Type {
	case "on_token_privilege_will_expire":
		startRenewal()
	case "on_p2p_lost", "on_token_privilege_did_expire":
		return fmt.Errorf("%w (%s, code %d)", errGatewayEnded, m.Type, m.Code)
	case "on_user_offline":
		if num(m.Body["uid"]) == s.videoUID {
			return errPublisherLeft
		}
	case "on_remove_video_stream":
		s.log.Debug().Msg("lake: the camera removed its video stream")
	case "on_add_video_stream":
		s.log.Debug().
			Bool("same", num(m.Body["uid"]) == s.videoUID && num(m.Body["ssrcId"]) == s.videoSSRC).
			Msg("lake: the camera announced a video stream")
	case "on_add_audio_stream":
		s.log.Debug().
			Bool("same", num(m.Body["ssrcId"]) == s.audioSSRC).
			Bool("camera", num(m.Body["uid"]) < minViewerUID).
			Msg("lake: an audio stream was announced after the join")
	}
	return s.handleStreamNotice(m)
}

func (s *Session) renewToken(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, renewTimeout)
	defer cancel()
	token, err := s.renew(ctx, s.params.UID)
	if err != nil {
		return err
	}
	s.log.Debug().Msg("lake: sending a new token")
	return s.send("renew_token", object{"token": token})
}

func (s *Session) isRenewal(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.renewID != "" && s.renewID == id
}

// control tells the camera that a viewer is here, which makes it publish.
// With resolution it also asks for the top resolution.
func (s *Session) control(resolution bool) error {
	commands := []any{object{
		"cmd": "run_action", "action": "sight-safe::check-user",
		"params": object{"userId": s.params.UserID},
	}}
	if resolution {
		commands = append(commands, object{
			"cmd": "set_property", "props": object{"camera::resolution": s.params.Resolution},
		})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sendCommandLocked(commands)
}

// maxTID is the last transaction id of a command, before 1 again.
const maxTID = 65000

// Action runs one action on the camera, such as a turn. The camera sends no
// reply that the session reads.
func (s *Session) Action(action string, params any) error {
	return s.command(object{"cmd": "run_action", "action": action, "params": params})
}

// SetProperty writes one property of the camera, such as spotlight::on.
// The session reads no reply.
func (s *Session) SetProperty(name string, value any) error {
	return s.command(object{"cmd": "set_property", "props": object{name: value}})
}

// command sends c with the next transaction id.
func (s *Session) command(c object) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tid = s.tid%maxTID + 1
	c["tid"], c["ts"] = s.tid, time.Now().UnixMilli()
	return s.sendCommandLocked(c)
}

func (s *Session) sendCommandLocked(command any) error {
	payload, err := json.Marshal(command)
	if err != nil {
		return err
	}
	if s.seal != nil {
		payload = s.seal.seal(payload)
	}
	return s.sendLocked("data_stream", object{
		"payload":       base64.StdEncoding.EncodeToString(payload),
		"syncWithAudio": false,
		"sendTs":        time.Since(s.start).Milliseconds(),
	})
}

func (s *Session) send(kind string, body object) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sendLocked(kind, body)
}

func (s *Session) sendLocked(kind string, body object) error {
	id := newID()
	if kind == "renew_token" {
		s.renewID = id
	}
	_ = s.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if err := s.conn.WriteJSON(object{"_id": id, "_type": kind, "_message": body}); err != nil {
		return fmt.Errorf("gateway: %s: %w", kind, err)
	}
	return nil
}

// gatewayCodec is videoCodec in the gateway's messages.
const gatewayCodec = "h265"

// joinMessage has the values of the Agora Web SDK 4.24.0.
func (s *Session) joinMessage(o *offer, e edge, key string) object {
	return object{
		"session_id":           newID(),
		"process_id":           "process-" + newID(),
		"app_id":               s.params.AppID,
		"channel_name":         s.params.Channel,
		"channel_key":          s.params.Token,
		"uid":                  s.params.UID,
		"p2p_id":               1,
		"sdk_version":          "4.24.0",
		"browser":              "Wyze Bridge WebRTC receiver",
		"mode":                 "rtc",
		"codec":                gatewayCodec,
		"role":                 "host",
		"has_changed_gateway":  false,
		"ap_response":          e.lookup,
		"extend":               "",
		"details":              object{},
		"features":             object{"rejoin": true},
		"join_ts":              time.Now().UnixMilli(),
		"ortc":                 o.ortc(),
		"default_video_stream": 0,
		"aes_mode":             "aes-128-gcm2",
		"aes_secret":           key,
		"aes_salt":             base64.StdEncoding.EncodeToString(s.params.Salt),
		"aes_encrypt":          true,
		"attributes": object{"userAttributes": object{
			"enablePublishedUserList":      true,
			"maxSubscription":              50,
			"enableUserLicenseCheck":       true,
			"enableRTX":                    true,
			"enableInstantVideo":           false,
			"enableDataStream2":            false,
			"enableAutFeedback":            true,
			"enableUserAutoRebalanceCheck": true,
			"enableXR":                     true,
			"enableLossbasedBwe":           true,
			"enableAutCC":                  true,
			"enablePreallocPC":             false,
			"enablePubTWCC":                false,
			"enableSubTWCC":                true,
			"enablePubRTX":                 true,
			"enableSubRTX":                 true,
		}},
	}
}
