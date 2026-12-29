package go2rtcmgr

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Go2RTCConfig is the YAML config for go2rtc.
type Go2RTCConfig struct {
	Log     LogConfig         `yaml:"log"`
	API     APIConfig         `yaml:"api"`
	RTSP    RTSPConfig        `yaml:"rtsp"`
	WebRTC  WebRTCConfig      `yaml:"webrtc"`
	FFmpeg  map[string]string `yaml:"ffmpeg,omitempty"`
	Streams map[string]any    `yaml:"streams,omitempty"`
}

// LogConfig controls go2rtc logging.
type LogConfig struct {
	Level  string `yaml:"level"`
	WebRTC string `yaml:"webrtc,omitempty"`
}

// APIConfig controls the go2rtc HTTP API.
type APIConfig struct {
	Listen string `yaml:"listen"`
	Origin string `yaml:"origin"`
	// Username/Password enable HTTP Basic auth on /api/*. Empty =
	// unauthenticated (go2rtc's historical default). Loopback traffic
	// from wyze-bridge still authenticates the same way — the bridge
	// composes the same creds into its APIClient.
	Username string `yaml:"username,omitempty"`
	Password string `yaml:"password,omitempty"`
}

// RTSPConfig controls the go2rtc RTSP server.
type RTSPConfig struct {
	Listen   string `yaml:"listen"`
	Username string `yaml:"username,omitempty"`
	Password string `yaml:"password,omitempty"`
}

// WebRTCConfig controls WebRTC settings.
type WebRTCConfig struct {
	Listen     string      `yaml:"listen"`
	ICEServers []ICEServer `yaml:"ice_servers,omitempty"`
	Candidates []string    `yaml:"candidates,omitempty"`
}

// ICEServer represents a STUN/TURN server.
type ICEServer struct {
	URLs []string `yaml:"urls"`
}

// StreamEntry is one operator stream in go2rtc.yaml. Camera streams
// are added at runtime through the API.
type StreamEntry struct {
	Name string
	URL  string
}

// StreamAuthEntry represents a parsed STREAM_AUTH user credential.
type StreamAuthEntry struct {
	Username string
	Password string
	Cameras  []string // empty = all cameras
}

// ConfigBuilder builds go2rtc YAML configuration.
type ConfigBuilder struct {
	logLevel        string
	webrtcLogLevel  string
	substreamWidths []int
	fullSubstream   bool
	lensHeights     [][2]int
	stunServer      string
	wbIP            string
	streamAuth      []StreamAuthEntry

	// Listener ports (defaults populated by NewConfigBuilder).
	apiPort    int
	rtspPort   int
	webrtcPort int

	// go2rtc /api/* Basic-auth. Empty = no auth (default).
	apiUsername string
	apiPassword string

	// Extra streams supplied by the operator via GO2RTC_EXTRA_STREAMS
	// or the HA add-on's `go2rtc.extra_streams` option: the only
	// entries of the `streams:` map.
	extraStreams []StreamEntry
	// extraYAML is appended verbatim to the generated YAML after the
	// managed section. Escape hatch for anything the typed struct
	// doesn't model (custom go2rtc `publish:`/`hass:` blocks, ONVIF
	// discovery, etc.). No validation beyond parse-time YAML checks.
	extraYAML string
}

// NewConfigBuilder creates a new builder for go2rtc config.
func NewConfigBuilder(logLevel, stunServer, wbIP string) *ConfigBuilder {
	return &ConfigBuilder{
		logLevel:   logLevel,
		stunServer: stunServer,
		wbIP:       wbIP,
		apiPort:    1984,
		rtspPort:   8554,
		webrtcPort: 8889,
	}
}

// SetAPIPort overrides the go2rtc HTTP API listen port. Zero = keep default.
func (b *ConfigBuilder) SetAPIPort(port int) {
	if port > 0 {
		b.apiPort = port
	}
}

// SetRTSPPort overrides the go2rtc RTSP listen port. Zero = keep default.
func (b *ConfigBuilder) SetRTSPPort(port int) {
	if port > 0 {
		b.rtspPort = port
	}
}

// SetWebRTCPort overrides the go2rtc WebRTC HTTP listen port. Zero = keep default.
func (b *ConfigBuilder) SetWebRTCPort(port int) {
	if port > 0 {
		b.webrtcPort = port
	}
}

// APIPort returns the currently configured API port. main.go uses
// this to build the APIClient base URL after calling SetAPIPort.
func (b *ConfigBuilder) APIPort() int { return b.apiPort }

// SetAPIAuth enables HTTP Basic auth on go2rtc's /api/* endpoints.
// Both fields must be non-empty to take effect; an empty pair is a no-op
// so the operator can leave the env vars unset without accidentally
// enabling auth with blank credentials.
func (b *ConfigBuilder) SetAPIAuth(username, password string) {
	if username == "" || password == "" {
		return
	}
	b.apiUsername = username
	b.apiPassword = password
}

// apiCreds resolves the go2rtc API auth: SetAPIAuth when given, else the
// first STREAM_AUTH user, so an operator who protects the streams also
// protects the API. go2rtc lets loopback clients skip the check.
func (b *ConfigBuilder) apiCreds() (username, password string) {
	if b.apiUsername != "" {
		return b.apiUsername, b.apiPassword
	}
	for _, e := range b.streamAuth {
		if e.Username != "" && e.Password != "" {
			return e.Username, e.Password
		}
	}
	return "", ""
}

// APIUsername / APIPassword expose the resolved API auth so main.go can
// mint an APIClient that speaks the same credentials to go2rtc.
func (b *ConfigBuilder) APIUsername() string { u, _ := b.apiCreds(); return u }
func (b *ConfigBuilder) APIPassword() string { _, p := b.apiCreds(); return p }

// AddExtraStream registers an operator-supplied stream (from
// GO2RTC_EXTRA_STREAMS or HA options).
func (b *ConfigBuilder) AddExtraStream(entry StreamEntry) {
	b.extraStreams = append(b.extraStreams, entry)
}

// AppendRawYAML appends a fragment to the emitted YAML after the
// managed section. Called last during WriteConfig; fragment is not
// re-indented or re-validated by us — pass a valid go2rtc YAML block.
func (b *ConfigBuilder) AppendRawYAML(fragment string) {
	b.extraYAML = fragment
}

// SetWebRTCLogLevel sets go2rtc's webrtc module log level. At trace,
// go2rtc logs each KVS signaling message it sends and receives.
func (b *ConfigBuilder) SetWebRTCLogLevel(level string) {
	b.webrtcLogLevel = level
}

// ParseExtraStreams parses the GO2RTC_EXTRA_STREAMS format:
//
//	"name=source,name=source[;name=source]"
//
// Comma OR semicolon separates entries; each entry is name=source_url.
// Names are trimmed; sources are taken as-is (may contain any URL/scheme
// go2rtc understands). Entries missing an `=` are skipped silently — the
// intent is that operators can hand the string back through unchanged from
// the HA add-on without a schema round-trip.
func ParseExtraStreams(raw string) []StreamEntry {
	if raw == "" {
		return nil
	}
	// Normalize semicolons to commas so we accept either separator.
	normalized := strings.ReplaceAll(raw, ";", ",")
	var entries []StreamEntry
	for tok := range strings.SplitSeq(normalized, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		eq := strings.Index(tok, "=")
		if eq <= 0 || eq == len(tok)-1 {
			continue
		}
		name := strings.TrimSpace(tok[:eq])
		src := strings.TrimSpace(tok[eq+1:])
		if name == "" || src == "" {
			continue
		}
		entries = append(entries, StreamEntry{Name: name, URL: src})
	}
	return entries
}

// SetStreamAuth sets the parsed STREAM_AUTH entries.
func (b *ConfigBuilder) SetStreamAuth(entries []StreamAuthEntry) {
	b.streamAuth = entries
}

// SetSubstreamWidths adds a go2rtc ffmpeg preset for each substream
// width in use.
func (b *ConfigBuilder) SetSubstreamWidths(widths []int) {
	b.substreamWidths = widths
}

// SetFullSubstream adds the go2rtc ffmpeg preset of FullSubstreamSource.
func (b *ConfigBuilder) SetFullSubstream(on bool) {
	b.fullSubstream = on
}

// SetLensPresets adds the go2rtc ffmpeg presets of LensSource for each pair
// of picture heights.
func (b *ConfigBuilder) SetLensPresets(heights [][2]int) {
	b.lensHeights = heights
}

// SubstreamSuffix is added to a camera name for its substream.
const SubstreamSuffix = "_sub"

// LightSuffix is added to a camera name for the TUTK stream that carries
// light commands for a camera that streams over WebRTC.
const LightSuffix = "_tutk"

// substreamPreset is the go2rtc ffmpeg template for one width. The
// width is in the template, not in #width=: go2rtc scales to W:-1,
// which can give an odd height, and libx264 refuses that.
func substreamPreset(width int) string {
	return fmt.Sprintf("h264/sub%d", width)
}

// SubstreamSource is the go2rtc source of cam's substream. go2rtc runs
// ffmpeg only while the substream has a viewer, and feeds it from the
// camera's own stream, so the camera has one connection.
func SubstreamSource(cam string, width int) string {
	return "ffmpeg:" + cam + "#video=" + substreamPreset(width) + "#audio=copy"
}

// oneSlice makes x264 encode each picture as one slice. The zerolatency tune
// makes one per thread, and UniFi Protect shows only the first one correctly.
// The cost is a delay of one picture for each thread after the first.
const oneSlice = " -x264-params sliced-threads=0"

// fullSubstreamPreset is the go2rtc ffmpeg template of a full-size
// H.264 substream.
const fullSubstreamPreset = "h264/full"

// fullSubstreamArgs keeps the size and frame rate of the source. It sets
// no level: x264 finds the one that fits, 5.0 for 2K and 5.1 for 4K.
// go2rtc's own h264 template says 4.1, which is too low for both.
const fullSubstreamArgs = "-c:v libx264 -g 40 -preset:v ultrafast -tune:v zerolatency" +
	" -crf 26 -maxrate 8M -bufsize 8M -threads 4 -pix_fmt:v yuv420p" + oneSlice

// FullSubstreamSource is SubstreamSource with the size of cam's stream.
func FullSubstreamSource(cam string) string {
	return "ffmpeg:" + cam + "#video=" + fullSubstreamPreset + "#audio=copy"
}

// LensSuffix and the lens number are added to a camera name for the stream
// of one lens.
const LensSuffix = "_lens"

// StackedLenses is the number of lens pictures that LensSource divides a
// picture into.
const StackedLenses = 2

func lensPreset(lens int, heights [2]int) string {
	if heights[0] == heights[1] {
		return fmt.Sprintf("h264/lens%dof%d", lens, StackedLenses)
	}
	return fmt.Sprintf("h264/lens%dof%dx%d", lens, heights[0], heights[1])
}

// lensArgs cuts the picture of one lens out of a stacked picture. The
// camera sends one slice for the full picture, so this needs a transcode.
func lensArgs(lens int, heights [2]int) string {
	from, to := LensRows(lens, heights, heights[0]+heights[1])
	return fullSubstreamArgs + fmt.Sprintf(" -vf crop=iw:ih*%d/%d:0:ih*%d/%d", to-from, heights[0]+heights[1], from, heights[0]+heights[1])
}

// LensRows gives the lines [from, to) of one lens in a stacked picture of
// height lines. heights is the ratio of the top and the bottom picture.
func LensRows(lens int, heights [2]int, height int) (from, to int) {
	cut := height * heights[0] / (heights[0] + heights[1])
	if lens == 1 {
		return 0, cut
	}
	return cut, height
}

// LensSource is the go2rtc source of one lens of cam; lens 1 is the top of
// the picture. As with SubstreamSource, ffmpeg runs only for a viewer.
func LensSource(cam string, lens int, heights [2]int) string {
	return "ffmpeg:" + cam + "#video=" + lensPreset(lens, heights) + "#audio=copy"
}

// CopySubstreamSource is a substream that re-serves cam's own stream
// with no transcode, so the camera has one connection.
func CopySubstreamSource(cam string) string {
	return "ffmpeg:" + cam + "#video=copy#audio=copy"
}

// substreamArgs is a light H.264 encode for many small tiles at once:
// baseline, 15 fps, 1.2 Mbps cap. scale=W:-2 keeps the aspect with an
// even height. width must be even (config.EvenWidth).
func substreamArgs(width int) string {
	return "-c:v libx264 -g 30 -profile:v baseline -preset:v ultrafast -tune:v zerolatency" +
		" -crf 28 -maxrate 1200k -bufsize 1200k -r 15 -threads 2 -pix_fmt:v yuv420p" + oneSlice +
		fmt.Sprintf(" -vf scale=%d:-2", width)
}

// RTSPCreds returns the user that go2rtc's RTSP server asks for: the
// STREAM_AUTH entry when there is exactly one and it has no camera
// list. Otherwise RTSP has no auth and both are empty.
func RTSPCreds(entries []StreamAuthEntry) (username, password string) {
	if len(entries) == 1 && len(entries[0].Cameras) == 0 {
		return entries[0].Username, entries[0].Password
	}
	return "", ""
}

// ParseStreamAuth parses the STREAM_AUTH format: "user:pass@cam1,cam2|user2:pass2"
func ParseStreamAuth(raw string) []StreamAuthEntry {
	if raw == "" {
		return nil
	}
	var entries []StreamAuthEntry
	for segment := range strings.SplitSeq(raw, "|") {
		segment = strings.TrimSpace(segment)
		if segment == "" {
			continue
		}
		// Split on @ to separate creds from camera list
		credPart := segment
		var cams []string
		if atIdx := strings.Index(segment, "@"); atIdx >= 0 {
			credPart = segment[:atIdx]
			camStr := segment[atIdx+1:]
			for c := range strings.SplitSeq(camStr, ",") {
				c = strings.TrimSpace(c)
				if c != "" {
					cams = append(cams, c)
				}
			}
		}
		// Split creds on : for user:pass
		parts := strings.SplitN(credPart, ":", 2)
		if len(parts) != 2 {
			continue
		}
		entries = append(entries, StreamAuthEntry{
			Username: parts[0],
			Password: parts[1],
			Cameras:  cams,
		})
	}
	return entries
}

// Build generates the Go2RTCConfig struct.
func (b *ConfigBuilder) Build() *Go2RTCConfig {
	apiUser, apiPass := b.apiCreds()
	cfg := &Go2RTCConfig{
		Log: LogConfig{Level: b.logLevel, WebRTC: b.webrtcLogLevel},
		API: APIConfig{
			Listen:   fmt.Sprintf(":%d", b.apiPort),
			Origin:   "*", // needed for bridge WebUI on :5080 to use WebRTC player
			Username: apiUser,
			Password: apiPass,
		},
		RTSP: RTSPConfig{Listen: fmt.Sprintf(":%d", b.rtspPort)},
		WebRTC: WebRTCConfig{
			Listen: fmt.Sprintf(":%d", b.webrtcPort),
		},
		// Streams is nil when empty so YAML omits the key entirely.
		// go2rtc parses an empty flow-style `streams: {}` unreliably.
	}

	if b.stunServer != "" {
		cfg.WebRTC.ICEServers = []ICEServer{
			{URLs: []string{b.stunServer}},
		}
	}

	if b.wbIP != "" {
		cfg.WebRTC.Candidates = []string{
			fmt.Sprintf("%s:%d", b.wbIP, b.webrtcPort),
		}
	}

	cfg.RTSP.Username, cfg.RTSP.Password = RTSPCreds(b.streamAuth)

	presets := map[string]string{}
	for _, w := range b.substreamWidths {
		if w > 0 {
			presets[substreamPreset(w)] = substreamArgs(w)
		}
	}
	if b.fullSubstream {
		presets[fullSubstreamPreset] = fullSubstreamArgs
	}
	for _, heights := range b.lensHeights {
		for lens := 1; lens <= StackedLenses; lens++ {
			presets[lensPreset(lens, heights)] = lensArgs(lens, heights)
		}
	}
	if len(presets) > 0 {
		cfg.FFmpeg = presets
	}

	if len(b.extraStreams) > 0 {
		cfg.Streams = make(map[string]any, len(b.extraStreams))
	}
	for _, s := range b.extraStreams {
		var sources []string
		if s.URL != "" {
			sources = []string{s.URL}
		} else {
			sources = []string{}
		}
		cfg.Streams[s.Name] = sources
	}

	return cfg
}

// WriteConfig writes the go2rtc YAML config file.
func (b *ConfigBuilder) WriteConfig(path string) error {
	cfg := b.Build()
	extra, ffmpeg := splitFFmpeg(b.extraYAML)
	if len(ffmpeg) > 0 {
		if cfg.FFmpeg == nil {
			cfg.FFmpeg = map[string]string{}
		}
		maps.Copy(cfg.FFmpeg, ffmpeg)
	}

	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	// Operator's GO2RTC_EXTRA_YAML escape hatch. Emitted after a
	// visible marker so anyone reading the file understands what's
	// managed vs. what came in verbatim.
	if strings.TrimSpace(extra) != "" {
		data = append(data, []byte(
			"\n# --- managed by wyze-bridge; anything above is regenerated ---\n"+
				"# GO2RTC_EXTRA_YAML (verbatim operator input):\n")...)
		if !strings.HasSuffix(extra, "\n") {
			extra += "\n"
		}
		data = append(data, []byte(extra)...)
	}

	return os.WriteFile(path, data, 0644)
}

// splitFFmpeg takes the top-level `ffmpeg:` section out of the operator's
// YAML, because go2rtc refuses a file with two of them and the managed part
// has one. It returns YAML that it cannot read as it is.
func splitFFmpeg(extra string) (rest string, ffmpeg map[string]string) {
	var doc yaml.Node
	if yaml.Unmarshal([]byte(extra), &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return extra, nil
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "ffmpeg" {
			continue
		}
		if root.Content[i+1].Decode(&ffmpeg) != nil {
			return extra, nil
		}
		root.Content = slices.Delete(root.Content, i, i+2)
		if len(root.Content) == 0 {
			return "", ffmpeg
		}
		data, err := yaml.Marshal(&doc)
		if err != nil {
			return extra, nil
		}
		return string(data), ffmpeg
	}
	return extra, nil
}
