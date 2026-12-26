package lake

import (
	"bytes"
	"context"
	"crypto/aes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// testOffer has the shape of go2rtc's offer.
const testOffer = "v=0\r\n" +
	"o=- 1 2 IN IP4 0.0.0.0\r\ns=-\r\nt=0 0\r\n" +
	"a=fingerprint:sha-256 AA:BB\r\n" +
	"a=group:BUNDLE 0 1\r\n" +
	"m=video 9 UDP/TLS/RTP/SAVPF 96 100\r\nc=IN IP4 0.0.0.0\r\n" +
	"a=setup:actpass\r\na=mid:0\r\na=ice-ufrag:ufrag\r\na=ice-pwd:pwd\r\n" +
	"a=rtpmap:96 H264/90000\r\na=fmtp:96 packetization-mode=1;profile-level-id=42001f\r\n" +
	"a=rtpmap:100 H265/90000\r\na=rtcp-fb:100 nack \r\na=rtcp-fb:100 nack pli\r\n" +
	"a=extmap:4/recvonly http://example/twcc\r\n" +
	"a=recvonly\r\n" +
	"m=audio 9 UDP/TLS/RTP/SAVPF 101\r\nc=IN IP4 0.0.0.0\r\n" +
	"a=mid:1\r\na=rtpmap:101 opus/48000/2\r\na=fmtp:101 minptime=10;useinbandfec=1\r\na=recvonly\r\n"

// testORTC is a gateway reply. The numbers come as the wire has them.
const testORTC = `{
	"iceParameters":{"iceUfrag":"gu","icePwd":"gp","candidates":[{"ip":"192.0.2.1","port":4700}]},
	"dtlsParameters":{"fingerprints":[{"hashFunction":"sha-256","fingerprint":"CC:DD"}]},
	"rtpCapabilities":{"send":{},"sendrecv":{
		"videoCodecs":[{"payloadType":100,"rtpMap":{"encodingName":"H265","clockRate":90000},
			"rtcpFeedbacks":[{"type":"nack"},{"type":"nack","parameter":"pli"}],
			"fmtp":{"parameters":{"b":1,"a":"x"}}}],
		"audioCodecs":[{"payloadType":101,"rtpMap":{"encodingName":"opus","clockRate":48000,"encodingParameters":2}}],
		"videoExtensions":[{"entry":9,"extensionName":"http://example/twcc"},{"entry":3,"extensionName":"http://example/other"}]
	}}}`

func decode(t *testing.T, s string) object {
	t.Helper()
	var o object
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestOfferCodec(t *testing.T) {
	for _, codec := range []string{"h264", "h265"} {
		o, err := parseOffer(testOffer, codec)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, c := range o.medias[0].codecs {
			names = append(names, str(obj(c["rtpMap"])["encodingName"]))
		}
		if len(names) != 1 || !strings.EqualFold(names[0], codec) {
			t.Errorf("%s: offer has %v", codec, names)
		}
	}
}

func TestOfferORTC(t *testing.T) {
	o, err := parseOffer(testOffer, "h265")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(o.ortc())
	ortc := decode(t, string(raw))

	recv := obj(obj(ortc["rtpCapabilities"])["recv"])
	video := array(recv["videoCodecs"])
	if len(video) != 1 || str(obj(obj(video[0])["rtpMap"])["encodingName"]) != "H265" {
		t.Errorf("video codecs %v, want H265 alone", video)
	}
	if fb := array(obj(video[0])["rtcpFeedbacks"]); len(fb) != 2 || str(obj(fb[1])["parameter"]) != "pli" {
		t.Errorf("feedbacks %v", fb)
	}
	if audio := array(recv["audioCodecs"]); len(audio) != 1 || str(obj(obj(audio[0])["rtpMap"])["encodingParameters"]) != "2" {
		t.Errorf("audio codecs %v", audio)
	}
	if ext := array(recv["videoExtensions"]); len(ext) != 1 || num(obj(ext[0])["entry"]) != 4 {
		t.Errorf("extensions %v", ext)
	}
	if send := array(obj(obj(ortc["rtpCapabilities"])["send"])["videoCodecs"]); len(send) != 0 {
		t.Errorf("send codecs %v for a receiver", send)
	}
	if str(obj(ortc["iceParameters"])["iceUfrag"]) != "ufrag" || str(obj(array(obj(ortc["dtlsParameters"])["fingerprints"])[0])["fingerprint"]) != "AA:BB" {
		t.Errorf("transport %v", ortc)
	}
}

func TestParseOfferErrors(t *testing.T) {
	for name, sdp := range map[string]string{
		"empty":        "",
		"no H265":      strings.ReplaceAll(testOffer, "H265", "VP8"),
		"no transport": strings.ReplaceAll(testOffer, "a=ice-pwd:pwd\r\n", ""),
		"bad rtpmap":   strings.ReplaceAll(testOffer, "opus/48000/2", "opus"),
		"data channel": testOffer + "m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n",
	} {
		if _, err := parseOffer(sdp, "h265"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestAnswer(t *testing.T) {
	o, err := parseOffer(testOffer, "h265")
	if err != nil {
		t.Fatal(err)
	}
	video := object{"uid": 7.0, "ssrcId": 4000000000.0}
	answer, err := o.answer(decode(t, testORTC), video, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"a=group:BUNDLE 0 1", "a=ice-lite",
		"m=video 9 UDP/TLS/RTP/SAVPF 100", "a=ice-ufrag:gu", "a=ice-pwd:gp", "a=fingerprint:sha-256 CC:DD",
		"a=candidate:gateway0 1 udp 2103266323 192.0.2.1 4700 typ host",
		"a=extmap:4 http://example/twcc", "a=sendonly",
		"a=rtpmap:100 H265/90000", "a=rtcp-fb:100 nack", "a=rtcp-fb:100 nack pli", "a=fmtp:100 a=x;b=1",
		"a=ssrc:4000000000 cname:lake",
		"m=audio 9 UDP/TLS/RTP/SAVPF 101", "a=rtpmap:101 opus/48000/2", "a=inactive",
	} {
		if !strings.Contains(answer, want+"\r\n") {
			t.Errorf("answer has no %q:\n%s", want, answer)
		}
	}
	if strings.Contains(answer, "example/other") {
		t.Error("answer has an extension that is not in the offer")
	}

	answer, err = o.answer(decode(t, testORTC), video, object{"uid": 7.0, "ssrcId": 43.0}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, audio, _ := strings.Cut(answer, "m=audio ")
	if strings.Contains(answer, "a=inactive") || !strings.Contains(audio, "a=sendonly\r\n") || !strings.Contains(audio, "a=ssrc:43 msid:lake lake-audio\r\n") {
		t.Errorf("answer with audio:\n%s", answer)
	}

	if _, err := o.answer(decode(t, testORTC), object{}, nil, ""); err == nil {
		t.Error("no error without an SSRC")
	}
	if _, err := o.answer(object{}, object{"ssrcId": 1.0}, nil, ""); err == nil {
		t.Error("no error without transport values")
	}
}

func testParams() *wyzeapi.LakeSession {
	return &wyzeapi.LakeSession{
		AppID: "app", Channel: "chan", Token: "token", UID: 12345, UserID: "user-1",
		Key: strings.Repeat("k", 32), Salt: bytes.Repeat([]byte{7}, 32), Resolution: "2.5k", Codec: "h265",
	}
}

// open reverses seal, and checks its header.
func open(t *testing.T, params *wyzeapi.LakeSession, wantSeq uint16, sealed []byte) []byte {
	t.Helper()
	s, err := newSealer(params)
	if err != nil {
		t.Fatal(err)
	}
	if len(sealed) < sealHeaderSize {
		t.Fatalf("sealed payload has %d bytes", len(sealed))
	}
	header, body := sealed[:sealHeaderSize], sealed[sealHeaderSize:]
	sum := binary.BigEndian.Uint16(header[8:])
	plain, err := s.aead.Open(nil, s.iv, body, []byte{byte(sum), byte(sum >> 8)})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if binary.BigEndian.Uint32(header) != 0 || binary.BigEndian.Uint16(header[4:]) != wantSeq {
		t.Errorf("header % x, want sequence %d", header, wantSeq)
	}
	size := int(binary.BigEndian.Uint16(header[6:]))
	if len(plain)%aes.BlockSize != 0 || size >= len(plain) {
		t.Errorf("%d bytes padded to %d", size, len(plain))
	}
	return plain[:size]
}

func TestSeal(t *testing.T) {
	params := testParams()
	s, err := newSealer(params)
	if err != nil {
		t.Fatal(err)
	}
	for i, plain := range []string{"", "short", strings.Repeat("x", 16), strings.Repeat("\xff", 1000)} {
		if got := open(t, params, uint16(i), s.seal([]byte(plain))); string(got) != plain {
			t.Errorf("got %d bytes, want %d", len(got), len(plain))
		}
	}
}

// gateway is a stand-in for Agora: the lookup service and one gateway server.
type gateway struct {
	t      *testing.T
	params *wyzeapi.LakeSession
	// joined runs after the join reply. It returns to close the socket.
	joined func(g *gateway)
	refuse bool

	conn *websocket.Conn
	in   chan object // the messages after the join
	join object
}

func (g *gateway) send(kind string, body object) {
	if err := g.conn.WriteJSON(object{"_id": 1, "_type": kind, "_message": body}); err != nil {
		g.t.Logf("gateway send: %v", err)
	}
}

// expect returns the next message of a type.
func (g *gateway) expect(kind string) object {
	timeout := time.After(5 * time.Second)
	for {
		select {
		case m, ok := <-g.in:
			if !ok {
				g.t.Errorf("socket closed before %s", kind)
				return nil
			}
			if str(m["_type"]) == kind {
				return m
			}
		case <-timeout:
			g.t.Errorf("no %s", kind)
			return nil
		}
	}
}

// commands decodes a data_stream message.
func (g *gateway) commands(m object) string {
	raw, err := base64.StdEncoding.DecodeString(str(obj(m["_message"])["payload"]))
	if err != nil {
		g.t.Errorf("payload: %v", err)
	}
	return string(raw)
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	up := websocket.Upgrader{}
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	g.conn, g.in = conn, make(chan object, 64)
	if err := conn.ReadJSON(&g.join); err != nil {
		g.t.Errorf("join: %v", err)
		return
	}
	if g.refuse {
		_ = conn.WriteJSON(object{"_id": g.join["_id"], "_result": "error", "_message": object{"error_code": 109}})
		return
	}
	_ = conn.WriteJSON(object{"_id": g.join["_id"], "_result": "success", "_message": object{"ortc": json.RawMessage(testORTC)}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.joined(g)
	}()
	go func() {
		defer close(g.in)
		for {
			var m object
			if conn.ReadJSON(&m) != nil {
				return
			}
			g.in <- m
		}
	}()
	<-done
}

const cameraUID = 777

func (g *gateway) cameraOnline() {
	g.send("on_user_online", object{"uid": cameraUID})
	g.send("on_add_video_stream", object{"uid": cameraUID, "video": true, "ssrcId": 42})
}

func (g *gateway) open(renew Renewer) (*Session, string, error) {
	srv := httptest.NewServer(g)
	g.t.Cleanup(srv.Close)
	o, err := parseOffer(testOffer, g.params.Codec)
	if err != nil {
		g.t.Fatal(err)
	}
	return join(context.Background(), g.params, o, edge{url: "ws" + strings.TrimPrefix(srv.URL, "http")}, renew, zerolog.Nop())
}

func runEnds(t *testing.T, s *Session, ctx context.Context) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end")
		return nil
	}
}

func TestSessionPublisherLeaves(t *testing.T) {
	g := &gateway{t: t, params: testParams()}
	g.joined = func(g *gateway) {
		// The camera starts on check-user, so it must come before any video.
		if c := g.commands(g.expect("data_stream")); !strings.Contains(c, "check-user") || !strings.Contains(c, "user-1") || strings.Contains(c, "resolution") {
			t.Errorf("first command %s", c)
		}
		g.cameraOnline()
		if c := g.commands(g.expect("data_stream")); !strings.Contains(c, `"camera::resolution":"2.5k"`) {
			t.Errorf("command for a camera that comes online: %s", c)
		}
		if sub := obj(g.expect("subscribe")["_message"]); num(sub["stream_id"]) != cameraUID || num(sub["ssrcId"]) != 42 {
			t.Errorf("subscribe %v", sub)
		}
		g.send("on_user_offline", object{"uid": 1}) // another viewer
		g.send("on_user_offline", object{"uid": cameraUID})
		for range g.in {
		}
	}
	s, answer, err := g.open(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(answer, "a=ssrc:42 ") {
		t.Errorf("answer:\n%s", answer)
	}
	if err := runEnds(t, s, context.Background()); !errors.Is(err, errPublisherLeft) {
		t.Errorf("Run = %v", err)
	}
	join := obj(g.join["_message"])
	if str(join["channel_name"]) != "chan" || str(join["channel_key"]) != "token" || num(join["uid"]) != 12345 || str(join["aes_secret"]) == "" {
		t.Errorf("join %v", join)
	}
}

// A camera can go back to a low resolution at any time, so each repeated
// control asks for the top one.
func TestSessionRepeatsResolution(t *testing.T) {
	old := controlInterval
	controlInterval = 10 * time.Millisecond
	defer func() { controlInterval = old }()

	g := &gateway{t: t, params: testParams()}
	g.joined = func(g *gateway) {
		g.expect("data_stream") // from the join
		g.cameraOnline()
		g.expect("data_stream") // for the camera that comes online
		for range 5 {
			c := g.commands(g.expect("data_stream"))
			if !strings.Contains(c, "check-user") || !strings.Contains(c, `"camera::resolution":"2.5k"`) {
				t.Errorf("control %s", c)
			}
		}
		g.send("on_user_offline", object{"uid": cameraUID})
		for range g.in {
		}
	}
	s, _, err := g.open(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := runEnds(t, s, context.Background()); !errors.Is(err, errPublisherLeft) {
		t.Errorf("Run = %v", err)
	}
}

// An HL_BCP announces an audio stream with the uid of its video, which has no
// packets, and one with another uid, which has the sound.
func TestSessionAudioUID(t *testing.T) {
	old := audioTimeout
	audioTimeout = 100 * time.Millisecond
	defer func() { audioTimeout = old }()
	for name, tt := range map[string]struct {
		announce func(g *gateway)
		want     string
	}{
		"sound first":    {func(g *gateway) { g.audio(3, 43); g.cameraOnline(); g.audio(cameraUID, 44) }, "a=ssrc:43 "},
		"sound last":     {func(g *gateway) { g.audio(cameraUID, 44); g.cameraOnline(); g.audio(3, 43) }, "a=ssrc:43 "},
		"only the empty": {func(g *gateway) { g.audio(cameraUID, 44); g.cameraOnline() }, "a=inactive"},
	} {
		t.Run(name, func(t *testing.T) {
			params := testParams()
			params.Audio, params.AudioUID = true, 3
			g := &gateway{t: t, params: params}
			g.joined = func(g *gateway) {
				tt.announce(g)
				for range g.in {
				}
			}
			s, answer, err := g.open(nil)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if !strings.Contains(answer, tt.want) || strings.Contains(answer, "a=ssrc:44 ") {
				t.Errorf("answer:\n%s", answer)
			}
		})
	}
}

func TestSessionSealed(t *testing.T) {
	params := testParams()
	params.Sealed = true
	g := &gateway{t: t, params: params}
	g.joined = func(g *gateway) {
		if c := open(t, params, 0, []byte(g.commands(g.expect("data_stream")))); !bytes.Contains(c, []byte("check-user")) {
			t.Errorf("sealed command %s", c)
		}
		g.cameraOnline()
		if c := open(t, params, 1, []byte(g.commands(g.expect("data_stream")))); !bytes.Contains(c, []byte("resolution")) {
			t.Errorf("sealed command %s", c)
		}
	}
	s, _, err := g.open(nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

func TestSessionAction(t *testing.T) {
	g := &gateway{t: t, params: testParams()}
	acted := make(chan struct{})
	g.joined = func(g *gateway) {
		g.cameraOnline()
		<-acted
		for tid := 1; tid <= 2; {
			c := g.commands(g.expect("data_stream"))
			if strings.Contains(c, "check-user") {
				continue
			}
			var m object
			if err := json.Unmarshal([]byte(c), &m); err != nil {
				t.Errorf("not one object: %s", c)
				return
			}
			if m["cmd"] != "run_action" || m["action"] != "a::b" || obj(m["params"])["k"] != "v" || num(m["tid"]) != int64(tid) || num(m["ts"]) == 0 {
				t.Errorf("action %d: %s", tid, c)
			}
			tid++
		}
	}
	s, _, err := g.open(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for range 2 {
		if err := s.Action("a::b", object{"k": "v"}); err != nil {
			t.Fatal(err)
		}
	}
	close(acted)
	if err := runEnds(t, s, context.Background()); err == nil {
		t.Error("Run ended with no error")
	}
}

func TestSessionRenewsToken(t *testing.T) {
	g := &gateway{t: t, params: testParams()}
	g.joined = func(g *gateway) {
		g.cameraOnline()
		g.send("on_token_privilege_will_expire", nil)
		m := g.expect("renew_token")
		if str(obj(m["_message"])["token"]) != "token2" {
			t.Errorf("renewal %v", m)
		}
		_ = g.conn.WriteJSON(object{"_id": m["_id"], "_result": "error", "_message": object{"code": 5}})
		for range g.in {
		}
	}
	s, _, err := g.open(func(_ context.Context, uid int) (string, error) {
		if uid != 12345 {
			t.Errorf("renewal for uid %d", uid)
		}
		return "token2", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runEnds(t, s, context.Background()); err == nil || !strings.Contains(err.Error(), "refused the new token (code 5)") {
		t.Errorf("Run = %v", err)
	}
}

func TestSessionRenewalFails(t *testing.T) {
	g := &gateway{t: t, params: testParams()}
	g.joined = func(g *gateway) {
		g.cameraOnline()
		g.send("on_token_privilege_will_expire", nil)
		for range g.in {
		}
	}
	failed := errors.New("no token")
	s, _, err := g.open(func(context.Context, int) (string, error) { return "", failed })
	if err != nil {
		t.Fatal(err)
	}
	if err := runEnds(t, s, context.Background()); !errors.Is(err, failed) {
		t.Errorf("Run = %v", err)
	}
}

func TestSessionEndsWithContext(t *testing.T) {
	g := &gateway{t: t, params: testParams()}
	left := make(chan struct{})
	g.joined = func(g *gateway) {
		g.cameraOnline()
		for range g.in {
		}
		close(left)
	}
	s, _, err := g.open(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if err := runEnds(t, s, ctx); err == nil {
		t.Error("no error")
	}
	select {
	case <-left:
	case <-time.After(5 * time.Second):
		t.Error("the gateway socket is still open")
	}
}

func (g *gateway) audio(uid, ssrc int) {
	g.send("on_add_audio_stream", object{"uid": uid, "audio": true, "ssrcId": ssrc})
}

// expectAudio checks the next audio subscription.
func (g *gateway) expectAudio(uid, ssrc int64) {
	for {
		m := g.expect("subscribe")
		if m == nil {
			return
		}
		sub := obj(m["_message"])
		if sub["stream_type"] != "audio" {
			continue
		}
		if num(sub["stream_id"]) != uid || num(sub["ssrcId"]) != ssrc {
			g.t.Errorf("audio subscribe %v", sub)
		}
		return
	}
}

// viewerUID is another viewer, who talks to the camera.
const viewerUID = 54321

func TestSessionAudio(t *testing.T) {
	old := audioTimeout
	audioTimeout = 100 * time.Millisecond
	defer func() { audioTimeout = old }()
	for name, announce := range map[string]func(g *gateway){
		"before the video": func(g *gateway) { g.audio(cameraUID, 43); g.cameraOnline(); g.expectAudio(cameraUID, 43) },
		"after the video":  func(g *gateway) { g.cameraOnline(); g.audio(cameraUID, 43); g.expectAudio(cameraUID, 43) },
		"another viewer": func(g *gateway) {
			g.audio(viewerUID, 99)
			g.cameraOnline()
			g.audio(cameraUID, 43)
			g.expectAudio(cameraUID, 43)
		},
		"other camera uid": func(g *gateway) {
			g.audio(viewerUID, 99)
			g.cameraOnline()
			g.audio(4, 98)
			g.audio(3, 43)
			g.expectAudio(3, 43)
		},
	} {
		t.Run(name, func(t *testing.T) {
			params := testParams()
			params.Audio = true
			g := &gateway{t: t, params: params}
			g.joined = func(g *gateway) {
				announce(g)
				// The camera starts its audio again.
				g.audio(viewerUID, 99)
				g.audio(cameraUID, 43)
				g.expectAudio(cameraUID, 43)
				g.send("on_user_offline", object{"uid": cameraUID})
				for range g.in {
				}
			}
			s, answer, err := g.open(nil)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(answer, "a=ssrc:42 ") || !strings.Contains(answer, "a=ssrc:43 ") {
				t.Errorf("answer:\n%s", answer)
			}
			if err := runEnds(t, s, context.Background()); !errors.Is(err, errPublisherLeft) {
				t.Errorf("Run = %v", err)
			}
		})
	}
}

// A camera with no audio still gives its video, and a session that wants no
// audio does not subscribe to it.
func TestSessionNoAudio(t *testing.T) {
	old := audioTimeout
	audioTimeout = 50 * time.Millisecond
	defer func() { audioTimeout = old }()
	for name, wanted := range map[string]bool{"camera has none": true, "not wanted": false} {
		t.Run(name, func(t *testing.T) {
			params := testParams()
			params.Audio = wanted
			g := &gateway{t: t, params: params}
			g.joined = func(g *gateway) {
				if wanted {
					g.audio(viewerUID, 99)
				} else {
					g.audio(cameraUID, 43)
				}
				g.cameraOnline()
				for m := range g.in {
					if obj(m["_message"])["stream_type"] == "audio" {
						t.Error("subscribed to audio")
					}
				}
			}
			s, answer, err := g.open(nil)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if !strings.Contains(answer, "a=ssrc:42 ") || !strings.Contains(answer, "a=inactive") {
				t.Errorf("answer:\n%s", answer)
			}
		})
	}
}

func TestJoinRefused(t *testing.T) {
	g := &gateway{t: t, params: testParams(), refuse: true}
	if _, _, err := g.open(nil); err == nil || !strings.Contains(err.Error(), "code 109") {
		t.Errorf("err = %v", err)
	}
}

func TestJoinNoVideo(t *testing.T) {
	old := joinTimeout
	joinTimeout = 200 * time.Millisecond
	defer func() { joinTimeout = old }()
	g := &gateway{t: t, params: testParams()}
	g.joined = func(g *gateway) {
		for range g.in {
		}
	}
	if _, _, err := g.open(nil); err == nil || !strings.Contains(err.Error(), "no video before the timeout (joined: true)") {
		t.Errorf("err = %v", err)
	}
}

func TestFindEdges(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		first := requests == 1
		mu.Unlock()
		if first {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		var req object
		if err := json.Unmarshal([]byte(r.FormValue("request")), &req); err != nil {
			t.Errorf("request: %v", err)
		}
		if b := obj(obj(array(req["request_bodies"])[0])["buffer"]); str(b["cname"]) != "chan" || str(b["key"]) != "token" {
			t.Errorf("request %v", req)
		}
		_, _ = w.Write([]byte(`{"enter_ts":1,"opid":2,"detail":{"19":"AA;sha-256 BB","x":"y"},"response_body":[
			{"buffer":{"code":0,"flag":1,"edges_services":[{"ip":"192.0.2.9","port":1}]}},
			{"buffer":{"code":0,"flag":4096,"cert":"cert","uid":12345,"edges_services":[
				{"ip":"192.0.2.1","port":4700},{"ip":"192.0.2.2","port":4701},{"ip":"evil.example/","port":4702}]}}]}`))
	}))
	defer srv.Close()
	old := lookupURLs
	lookupURLs = []string{srv.URL, srv.URL}
	defer func() { lookupURLs = old }()

	edges, err := findEdges(context.Background(), testParams())
	if err != nil {
		t.Fatal(err)
	}
	if len(edges) != 2 || edges[0].url != "wss://192-0-2-1.edge.agora.io:4700" || edges[1].url != "wss://192-0-2-2.edge.agora.io:4701" {
		t.Fatalf("edges %+v", edges)
	}
	if edges[0].fingerprint != "sha-256 AA" || edges[1].fingerprint != "sha-256 BB" {
		t.Errorf("fingerprints %q %q", edges[0].fingerprint, edges[1].fingerprint)
	}
	if str(edges[0].lookup["ticket"]) != "cert" || str(obj(edges[0].lookup["detail"])["x"]) != "y" {
		t.Errorf("lookup %v", edges[0].lookup)
	}
}
