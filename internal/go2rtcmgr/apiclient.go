package go2rtcmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// APIClient communicates with the go2rtc HTTP API.
type APIClient struct {
	baseURL    string
	httpClient *http.Client
	// slowClient has no timeout of its own; GetSnapshot uses it and
	// lets the caller's ctx decide, since a frame takes a camera dial.
	slowClient   *http.Client
	log          zerolog.Logger
	authUsername string
	authPassword string

	// mu lets one stream-table call at a time reach go2rtc. go2rtc
	// 1.9.14 guards its stream table on create and lookup but not when
	// it lists the table or deletes from it, and the Go runtime kills
	// the process when it catches a map being read and written at the
	// same moment. The bridge used to fire a camera's delete and add
	// alongside every other camera's at startup and on reconnects; one
	// at a time costs a few milliseconds per camera.
	mu sync.Mutex
}

// Unreachable reports an API call that failed because go2rtc itself
// wasn't there to answer (not running, or restarting), as opposed to
// go2rtc answering with an error about the stream.
func Unreachable(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// StatusError is go2rtc answering with an error status and its reason
// in the body ("streams: wyze: connect failed: discovery timeout"), as
// opposed to not answering at all. Wrapped into the errors callers
// see, so errors.As picks it out.
type StatusError struct {
	Status int
	Body   string
}

func (e *StatusError) Error() string { return fmt.Sprintf("%d %s", e.Status, e.Body) }

// StreamInfo contains details about a go2rtc stream.
type StreamInfo struct {
	Name      string         `json:"name"`
	Producers []ProducerInfo `json:"producers,omitempty"`
	Consumers []ConsumerInfo `json:"consumers,omitempty"`
}

// ProducerInfo describes a stream producer (source). go2rtc reports a
// bare {"url": ...} for a producer it hasn't dialed; once connected
// the object grows remote_addr, bytes_recv and per-track receivers
// with their own byte counters. The wyze:// source feeds its tracks
// through the receivers, so Receivers[].Bytes is where TUTK video
// shows up (bytes_recv stays 0 for it).
type ProducerInfo struct {
	URL string `json:"url,omitempty"`
	// Source is where a connected wyze:// producer pulls from; go2rtc
	// reports "url" for a producer it hasn't dialed and for the sources
	// it dials itself (webrtc, ffmpeg, rtsp), and an exec: producer
	// carries both. Read either through SourceURL.
	Source     string         `json:"source,omitempty"`
	RemoteAddr string         `json:"remote_addr,omitempty"`
	BytesRecv  int            `json:"bytes_recv,omitempty"`
	Medias     []any          `json:"medias,omitempty"`
	Receivers  []ReceiverInfo `json:"receivers,omitempty"`
	// Error is why the last dial or reconnect failed, and ErrorTime when.
	// A good connection clears both. Only IDisposable/go2rtc has them.
	Error     string    `json:"error,omitempty"`
	ErrorTime time.Time `json:"error_time,omitzero"`
}

// ReceiverInfo is one producer track's counters.
type ReceiverInfo struct {
	Bytes   int       `json:"bytes,omitempty"`
	Packets int       `json:"packets,omitempty"`
	Codec   CodecInfo `json:"codec"`
}

// CodecInfo names what a receiver carries; Type is "video" or "audio".
type CodecInfo struct {
	Name string `json:"codec_name,omitempty"`
	Type string `json:"codec_type,omitempty"`
}

// SourceURL is where this producer pulls from, whichever key go2rtc
// used for it.
func (p ProducerInfo) SourceURL() string {
	if p.URL != "" {
		return p.URL
	}
	return p.Source
}

// Connected reports whether go2rtc currently holds a connection to
// this producer, as opposed to just knowing its URL. While a reconnect
// fails, go2rtc still shows the connection that ended.
func (p ProducerInfo) Connected() bool {
	if p.Error != "" {
		return false
	}
	return p.RemoteAddr != "" || len(p.Receivers) > 0 || p.BytesRecv > 0
}

// Bytes is the total the producer has delivered on this connection.
func (p ProducerInfo) Bytes() int {
	n := p.BytesRecv
	for _, r := range p.Receivers {
		n += r.Bytes
	}
	return n
}

// DialError returns the newest dial error of the stream's producers, ""
// when none has one.
func (s *StreamInfo) DialError() (msg string, at time.Time) {
	for _, p := range s.Producers {
		if p.Error != "" && p.ErrorTime.After(at) {
			msg, at = strings.TrimPrefix(p.Error, "streams: "), p.ErrorTime
		}
	}
	return msg, at
}

// ProducerConnected reports whether any producer of the stream is
// connected.
func (s *StreamInfo) ProducerConnected() bool {
	for _, p := range s.Producers {
		if p.Connected() {
			return true
		}
	}
	return false
}

// ProducerBytes sums every producer's delivered bytes. go2rtc resets
// the counters when a producer reconnects, so callers comparing polls
// must treat a decrease as a fresh connection, not as negative flow.
func (s *StreamInfo) ProducerBytes() int {
	n := 0
	for _, p := range s.Producers {
		n += p.Bytes()
	}
	return n
}

// VideoBytes sums what the producers' video receivers delivered.
// known is false when no receiver says what it carries, a producer
// go2rtc hasn't dialed or an older go2rtc, and callers fall back to
// ProducerBytes rather than read the zero as no video.
//
// Counting the video track alone matters because both paths carry
// audio on a receiver of its own: a camera whose video stopped while
// audio kept coming would otherwise still read as live. It also skips
// the producer-level bytes_recv the WebRTC path reports, which lumps
// the two together.
func (s *StreamInfo) VideoBytes() (bytes int, known bool) {
	for _, p := range s.Producers {
		for _, r := range p.Receivers {
			if r.Codec.Type == "" {
				continue
			}
			known = true
			if r.Codec.Type == "video" {
				bytes += r.Bytes
			}
		}
	}
	return bytes, known
}

// AudioCodec is go2rtc's name for the first sound track that a producer
// sends, such as PCMU/8000/1, or "" for none.
func (s *StreamInfo) AudioCodec() string {
	for _, p := range s.Producers {
		for _, m := range p.Medias {
			// "audio, recvonly, PCMU/8000/1"
			str, _ := m.(string)
			parts := strings.Split(str, ", ")
			if len(parts) >= 3 && parts[0] == "audio" && parts[1] == "recvonly" {
				return parts[2]
			}
		}
	}
	return ""
}

// HasVideoReceiver reports whether any producer has a video track at
// all. False for the bare {"url": ...} go2rtc leaves for a stream it
// hasn't managed to dial.
func (s *StreamInfo) HasVideoReceiver() bool {
	for _, p := range s.Producers {
		for _, r := range p.Receivers {
			if r.Codec.Type == "video" {
				return true
			}
		}
	}
	return false
}

// ConsumerInfo describes a stream consumer.
type ConsumerInfo struct {
	URL    string `json:"url,omitempty"`
	Medias []any  `json:"medias,omitempty"`
}

// NewAPIClient creates a new go2rtc API client.
func NewAPIClient(baseURL string, log zerolog.Logger) *APIClient {
	return &APIClient{
		baseURL:    baseURL,
		httpClient: &http.Client{Timeout: 10 * time.Second},
		slowClient: &http.Client{},
		log:        log,
	}
}

// SetBasicAuth attaches HTTP Basic auth credentials to every request
// issued by this client. Empty username or password disables auth
// (both fields must be set for auth to be sent).
func (c *APIClient) SetBasicAuth(username, password string) {
	c.authUsername = username
	c.authPassword = password
}

// hasAuth reports whether Basic auth is configured.
func (c *APIClient) hasAuth() bool {
	return c.authUsername != "" && c.authPassword != ""
}

// applyAuth attaches Basic auth to a request when configured. Called
// from every method that constructs a request against the go2rtc API.
func (c *APIClient) applyAuth(req *http.Request) {
	if c.hasAuth() {
		req.SetBasicAuth(c.authUsername, c.authPassword)
	}
}

// BasicAuthCreds returns the configured username/password so the WebUI
// proxy layer (HLS reverse proxy + WS byte-copy) can forward the same
// credentials to go2rtc. Empty strings mean auth is off.
func (c *APIClient) BasicAuthCreds() (username, password string) {
	return c.authUsername, c.authPassword
}

// BaseURL returns the go2rtc base URL (e.g. "http://127.0.0.1:1984").
// Exposed so callers can proxy additional endpoints not covered by
// this client's method surface (HLS segments, etc).
func (c *APIClient) BaseURL() string {
	return c.baseURL
}

// Info is go2rtc's build information from GET /api.
type Info struct {
	Version  string `json:"version"`
	Revision string `json:"revision"`
}

// GetInfo returns the version and VCS revision of the running go2rtc.
func (c *APIClient) GetInfo(ctx context.Context) (*Info, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/api", nil)
	if err != nil {
		return nil, err
	}
	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get info: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get info: %d", resp.StatusCode)
	}

	var info Info
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, fmt.Errorf("decode info: %w", err)
	}
	return &info, nil
}

// ListStreams returns all configured streams.
func (c *APIClient) ListStreams(ctx context.Context) (map[string]*StreamInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/api/streams", nil)
	if err != nil {
		return nil, err
	}
	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list streams: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("list streams: %d %s", resp.StatusCode, string(body))
	}

	var result map[string]*StreamInfo
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode streams: %w", err)
	}
	return result, nil
}

// AddStream adds or updates a stream in go2rtc.
//
// An empty streamURL is valid — it registers the stream name without
// a source, which is what we want for streams fed by external RTSP
// PUSH (e.g. the gwell-proxy sidecar pushing Gwell H.264 via ffmpeg).
// Without the pre-registration go2rtc's RTSP server accepts the
// ANNOUNCE but closes the producer after a short grace period, which
// manifests as `av_interleaved_write_frame(): Broken pipe` on the
// ffmpeg side.
func (c *APIClient) AddStream(ctx context.Context, name, streamURL string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.Debug().Str("stream", name).Bool("placeholder", streamURL == "").Msg("adding stream to go2rtc")

	u := fmt.Sprintf("%s/api/streams?name=%s", c.baseURL, url.QueryEscape(name))
	if streamURL != "" {
		u += "&src=" + url.QueryEscape(streamURL)
	}

	// go2rtc uses PUT to create streams, POST is for redirecting
	req, err := http.NewRequestWithContext(ctx, "PUT", u, nil)
	if err != nil {
		return err
	}
	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// The *url.Error text has the source, with the camera's login or key.
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return fmt.Errorf("add stream %q: %w", name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		if c.configOnlyError(name, "add", resp.StatusCode, body) {
			return nil
		}
		return fmt.Errorf("add stream %q: %d %s", name, resp.StatusCode, string(body))
	}

	c.log.Debug().Str("name", name).Msg("stream added to go2rtc")
	return nil
}

// configOnlyError reports a 400 whose body starts with "yaml:". go2rtc
// changes the stream before it patches its config file, so only the
// config write failed: the stream change is live until go2rtc restarts.
func (c *APIClient) configOnlyError(name, op string, status int, body []byte) bool {
	msg := strings.TrimSpace(string(body))
	if status != http.StatusBadRequest || !strings.HasPrefix(msg, "yaml:") {
		return false
	}
	c.log.Warn().Str("stream", name).Str("op", op).Str("error", msg).
		Msg("go2rtc changed the stream but could not update its config file")
	return true
}

// DeleteStream removes a stream from go2rtc.
//
// go2rtc reads the stream to delete from src=, not name=. Asked with
// name= alone it took the request for "list everything" and deleted
// nothing, which is how this call behaved until 4.7.
func (c *APIClient) DeleteStream(ctx context.Context, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := fmt.Sprintf("%s/api/streams?src=%s", c.baseURL, url.QueryEscape(name))

	req, err := http.NewRequestWithContext(ctx, "DELETE", u, nil)
	if err != nil {
		return err
	}
	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("delete stream %q: %w", name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		if c.configOnlyError(name, "delete", resp.StatusCode, body) {
			return nil
		}
		return fmt.Errorf("delete stream %q: %d %s", name, resp.StatusCode, string(body))
	}

	c.log.Debug().Str("name", name).Msg("stream deleted from go2rtc")
	return nil
}

// GetStreamInfo returns detailed info for a specific stream.
func (c *APIClient) GetStreamInfo(ctx context.Context, name string) (*StreamInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := fmt.Sprintf("%s/api/streams?src=%s", c.baseURL, url.QueryEscape(name))

	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get stream info %q: %w", name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("get stream info %q: %d %s", name, resp.StatusCode, string(body))
	}

	var info StreamInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, fmt.Errorf("decode stream info: %w", err)
	}
	info.Name = name
	return &info, nil
}

// HasActiveProducer checks if a stream has an active producer (camera is connected).
func (c *APIClient) HasActiveProducer(ctx context.Context, name string) (bool, error) {
	streams, err := c.ListStreams(ctx)
	if err != nil {
		return false, err
	}

	info, ok := streams[name]
	if !ok {
		return false, nil
	}

	return len(info.Producers) > 0, nil
}

// GetSnapshot retrieves a JPEG snapshot from a stream.
func (c *APIClient) GetSnapshot(ctx context.Context, name string) ([]byte, error) {
	u := fmt.Sprintf("%s/api/frame.jpeg?src=%s", c.baseURL, url.QueryEscape(name))

	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	c.applyAuth(req)

	// No fixed timeout here: go2rtc dials the camera for the frame
	// and takes however long the dial takes to succeed or fail, which
	// on a dozing V3 or a doorbell whose signaling dropped is well past
	// the 10s the rest of the API gets. The caller's ctx is the limit.
	resp, err := c.slowClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get snapshot %q: %w", name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("get snapshot %q: %w", name, &StatusError{resp.StatusCode, strings.TrimSpace(string(body))})
	}

	jpeg, err := io.ReadAll(resp.Body)
	if err == nil && len(jpeg) == 0 {
		// A go2rtc that is not our fork answers a failed dial this way.
		err = fmt.Errorf("get snapshot %q: %w", name, &StatusError{resp.StatusCode, "no picture from the camera"})
	}
	return jpeg, err
}

// PlayToStream redirects src into the dst stream's consumer side
// (POST /api/streams?dst=&src=). For Wyze cameras this plays audio out of
// the camera speaker via go2rtc's backchannel.
func (c *APIClient) PlayToStream(ctx context.Context, dst, src string) error {
	u := fmt.Sprintf("%s/api/streams?dst=%s&src=%s", c.baseURL, url.QueryEscape(dst), url.QueryEscape(src))
	req, err := http.NewRequestWithContext(ctx, "POST", u, nil)
	if err != nil {
		return err
	}
	c.applyAuth(req)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("play to %q: %w", dst, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("play to %q: %d %s", dst, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// BackchannelCodec returns the go2rtc codec string of the stream's
// sendonly audio track (e.g. "PCML/16000/1"), or "" when the active
// producer has no speaker channel.
func (c *APIClient) BackchannelCodec(ctx context.Context, name string) (string, error) {
	info, err := c.GetStreamInfo(ctx, name)
	if err != nil {
		return "", err
	}
	for _, p := range info.Producers {
		for _, m := range p.Medias {
			s, ok := m.(string)
			if !ok {
				continue
			}
			// "audio, sendonly, PCML/16000/1"
			parts := strings.Split(s, ",")
			if len(parts) == 3 && strings.TrimSpace(parts[0]) == "audio" && strings.TrimSpace(parts[1]) == "sendonly" {
				return strings.TrimSpace(parts[2]), nil
			}
		}
	}
	return "", nil
}
