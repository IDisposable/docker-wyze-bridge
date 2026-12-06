package go2rtcmgr

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Go2RTCConfig is the YAML config for go2rtc.
type Go2RTCConfig struct {
	Log     LogConfig              `yaml:"log"`
	API     APIConfig              `yaml:"api"`
	RTSP    RTSPConfig             `yaml:"rtsp"`
	WebRTC  WebRTCConfig           `yaml:"webrtc"`
	Streams map[string]interface{} `yaml:"streams,omitempty"`
	Record  *RecordGlobalConfig    `yaml:"record,omitempty"`
}

// LogConfig controls go2rtc logging.
type LogConfig struct {
	Level string `yaml:"level"`
}

// APIConfig controls the go2rtc HTTP API.
type APIConfig struct {
	Listen string `yaml:"listen"`
	Origin string `yaml:"origin"`
	// Username/Password enable HTTP Basic auth on go2rtc's API. Empty =
	// unauthenticated (go2rtc's default). The bridge sends the same
	// creds on its own API calls and through its HLS/WS proxies.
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

// RecordGlobalConfig controls go2rtc's global recording.
type RecordGlobalConfig struct {
	OutputDir string `yaml:"output,omitempty"`
}

// StreamEntry contains the config for a single camera stream in go2rtc.
type StreamEntry struct {
	Name           string
	URL            string
	Record         bool
	RecordPath     string
	RecordDuration string
	RecordKeep     int // seconds, 0 = forever
}

// StreamAuthEntry represents a parsed STREAM_AUTH user credential.
type StreamAuthEntry struct {
	Username string
	Password string
	Cameras  []string // empty = all cameras
}

// ConfigBuilder builds go2rtc YAML configuration.
type ConfigBuilder struct {
	logLevel   string
	stunServer string
	wbIP       string
	streams    []StreamEntry
	streamAuth []StreamAuthEntry

	// go2rtc API Basic auth. Empty = no auth (default).
	apiUsername string
	apiPassword string
}

// NewConfigBuilder creates a new builder for go2rtc config.
func NewConfigBuilder(logLevel, stunServer, wbIP string) *ConfigBuilder {
	return &ConfigBuilder{
		logLevel:   logLevel,
		stunServer: stunServer,
		wbIP:       wbIP,
	}
}

// SetAPIAuth enables HTTP Basic auth on go2rtc's API endpoints.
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

// ValidateAPIAuth refuses API credentials that can't work as typed.
// HTTP Basic auth splits "user:pass" at the first colon, so a username
// with one never matches. go2rtc expands ${NAME} and ${NAME:default}
// in go2rtc.yaml before parsing it, so a credential containing "${"
// could load as something else, or break the file, which go2rtc then
// skips and starts with no sign-in at all. That second check applies
// only when the bridge writes go2rtc.yaml (writesConfig), not with an
// external GO2RTC_URL. Half-set credentials are not an error here:
// sign-in is simply off (see SetAPIAuth).
func ValidateAPIAuth(username, password string, writesConfig bool) error {
	if username == "" || password == "" {
		return nil
	}
	if strings.Contains(username, ":") {
		return errors.New("GO2RTC_API_USERNAME can't contain ':' (HTTP Basic auth splits user:password at the first colon)")
	}
	if writesConfig && (strings.Contains(username, "${") || strings.Contains(password, "${")) {
		return errors.New("GO2RTC_API_USERNAME and GO2RTC_API_PASSWORD can't contain \"${\" (go2rtc reads ${...} in its config as a variable)")
	}
	return nil
}

// APIUsername / APIPassword expose the resolved API auth so main.go can
// mint an APIClient that speaks the same credentials to go2rtc.
func (b *ConfigBuilder) APIUsername() string { return b.apiUsername }
func (b *ConfigBuilder) APIPassword() string { return b.apiPassword }

// AddStream adds a camera stream to the config.
func (b *ConfigBuilder) AddStream(entry StreamEntry) {
	b.streams = append(b.streams, entry)
}

// ClearStreams removes all streams.
func (b *ConfigBuilder) ClearStreams() {
	b.streams = nil
}

// SetStreamAuth sets the parsed STREAM_AUTH entries.
func (b *ConfigBuilder) SetStreamAuth(entries []StreamAuthEntry) {
	b.streamAuth = entries
}

// ParseStreamAuth parses the STREAM_AUTH format: "user:pass@cam1,cam2|user2:pass2"
func ParseStreamAuth(raw string) []StreamAuthEntry {
	if raw == "" {
		return nil
	}
	var entries []StreamAuthEntry
	for _, segment := range strings.Split(raw, "|") {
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
			for _, c := range strings.Split(camStr, ",") {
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
	cfg := &Go2RTCConfig{
		Log: LogConfig{Level: b.logLevel},
		API: APIConfig{
			Listen:   ":1984",
			Origin:   "*", // needed for bridge WebUI on :5080 to use WebRTC player
			Username: b.apiUsername,
			Password: b.apiPassword,
		},
		RTSP: RTSPConfig{Listen: ":8554"},
		WebRTC: WebRTCConfig{
			Listen: ":8889",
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
			fmt.Sprintf("%s:8889", b.wbIP),
		}
	}

	// Apply STREAM_AUTH to RTSP config
	// If there's a single global auth entry (no per-camera restriction), set it on RTSP
	if len(b.streamAuth) == 1 && len(b.streamAuth[0].Cameras) == 0 {
		cfg.RTSP.Username = b.streamAuth[0].Username
		cfg.RTSP.Password = b.streamAuth[0].Password
	}

	if len(b.streams) > 0 {
		cfg.Streams = make(map[string]interface{}, len(b.streams))
	}
	for _, s := range b.streams {
		// Empty URL means publish-only slot (Gwell cameras: go2rtc
		// reserves the stream name with no source, accepts RTSP PUBLISH
		// into it). YAML form is `name: []` — not `name: [""]`, which
		// go2rtc would treat as a single malformed source and spam
		// errors at startup.
		var sources []string
		if s.URL != "" {
			sources = []string{s.URL}
		} else {
			sources = []string{}
		}
		if s.Record && s.RecordPath != "" {
			cfg.Streams[s.Name] = map[string]interface{}{
				"sources":         sources,
				"record":          true,
				"record_path":     s.RecordPath,
				"record_duration": s.RecordDuration,
			}
		} else {
			cfg.Streams[s.Name] = sources
		}
	}

	return cfg
}

// WriteConfig writes the go2rtc YAML config file. The file can hold the
// API password, so it is made 0600 before the new content goes in,
// including when an older 0644 file was there.
func (b *ConfigBuilder) WriteConfig(path string) error {
	cfg := b.Build()

	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	// Add recording config as comments/structured entries for streams that need it
	// go2rtc handles recording per-stream via its API, but we set global config here
	var recordStreams []StreamEntry
	for _, s := range b.streams {
		if s.Record {
			recordStreams = append(recordStreams, s)
		}
	}

	if len(recordStreams) > 0 {
		// Append recording configuration as YAML
		var extra strings.Builder
		extra.WriteString("\n# Recording configuration\n")
		for _, s := range recordStreams {
			extra.WriteString(fmt.Sprintf("# Stream %q: record to %s\n", s.Name, s.RecordPath))
		}
		data = append(data, []byte(extra.String())...)
	}

	return writeFilePrivate(path, data)
}

// writeFilePrivate writes data to path, mode 0600. The mode is set
// before the content is written, so an older 0644 file is never
// readable by others while it holds the password. The file is
// rewritten in place, as os.WriteFile did, so a symlinked config, a
// single-file bind mount and a config directory the bridge can't
// write to all keep working. Chmod is best effort: storage without
// Unix permissions (SMB, ACL-only datasets) refuses it, and that must
// not stop the bridge from starting; the caller checks the result
// when the file holds a password (see ReadableByOthers).
func writeFilePrivate(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	_ = f.Chmod(0600)
	if err := f.Truncate(0); err != nil {
		f.Close()
		return fmt.Errorf("write config: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write config: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	return nil
}

// ReadableByOthers reports whether path's mode lets anyone but its
// owner read it. Used after WriteConfig to warn when storage refused
// the chmod and the file holds the API password.
func ReadableByOthers(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().Perm()&0044 != 0
}
