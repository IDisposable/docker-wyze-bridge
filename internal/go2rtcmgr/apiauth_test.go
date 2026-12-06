package go2rtcmgr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"gopkg.in/yaml.v3"
)

// awkwardPassword has every character that could break YAML quoting or
// a Basic auth header: colon, hash, both quotes and a leading space.
const awkwardPassword = ` pa:ss#wo'rd"x`

// todayYAML is what WriteConfig produced before API auth existed, for
// goldenBuilder. With API auth off the output must not change at all.
const todayYAML = "log:\n    level: warn\napi:\n    listen: :1984\n    origin: '*'\nrtsp:\n    listen: :8554\n    username: viewer\n    password: secret\nwebrtc:\n    listen: :8889\n    ice_servers:\n        - urls:\n            - stun:stun.example:19302\n    candidates:\n        - 192.168.1.50:8889\nstreams:\n    garage: []\n"

func goldenBuilder() *ConfigBuilder {
	b := NewConfigBuilder("warn", "stun:stun.example:19302", "192.168.1.50")
	b.SetStreamAuth([]StreamAuthEntry{{Username: "viewer", Password: "secret"}})
	b.AddStream(StreamEntry{Name: "garage"})
	return b
}

func writeAndRead(t *testing.T, b *ConfigBuilder) (string, []byte) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "go2rtc.yaml")
	if err := b.WriteConfig(p); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return p, data
}

func TestConfigBuilder_APIAuthOnlyWhenBothSet(t *testing.T) {
	for _, c := range []struct{ name, user, pass string }{
		{"neither", "", ""},
		{"username only", "admin", ""},
		{"password only", "", "secret"},
	} {
		b := goldenBuilder()
		b.SetAPIAuth(c.user, c.pass)
		if b.APIUsername() != "" || b.APIPassword() != "" {
			t.Errorf("%s: builder reports auth %q/%q, want none", c.name, b.APIUsername(), b.APIPassword())
		}
		if _, data := writeAndRead(t, b); string(data) != todayYAML {
			t.Errorf("%s: YAML changed:\n%s\nwant:\n%s", c.name, data, todayYAML)
		}
	}

	b := goldenBuilder()
	b.SetAPIAuth("admin", "secret")
	if b.APIUsername() != "admin" || b.APIPassword() != "secret" {
		t.Errorf("accessors = %q/%q", b.APIUsername(), b.APIPassword())
	}
	_, data := writeAndRead(t, b)
	var cfg Go2RTCConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.API.Username != "admin" || cfg.API.Password != "secret" {
		t.Errorf("api section = %+v, want username/password set", cfg.API)
	}
	if cfg.RTSP.Username != "viewer" {
		t.Errorf("STREAM_AUTH lost: %+v", cfg.RTSP)
	}
}

func TestConfigBuilder_APIPasswordRoundTrip(t *testing.T) {
	b := goldenBuilder()
	b.SetAPIAuth("admin #1", awkwardPassword)
	_, data := writeAndRead(t, b)
	var cfg Go2RTCConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("YAML does not parse: %v\n%s", err, data)
	}
	if cfg.API.Username != "admin #1" || cfg.API.Password != awkwardPassword {
		t.Errorf("round trip = %q/%q, want %q/%q", cfg.API.Username, cfg.API.Password, "admin #1", awkwardPassword)
	}
}

// TestValidateAPIAuth: credentials that can't work as typed are
// refused. A colon in the username never matches (Basic auth splits at
// the first colon); "${" is a variable to go2rtc's config loader.
func TestValidateAPIAuth(t *testing.T) {
	for _, c := range []struct {
		user, pass   string
		writesConfig bool // false = external GO2RTC_URL, no go2rtc.yaml written
		ok           bool
	}{
		{"", "", true, true},
		{"admin", "", true, true},  // half set: sign-in is off, nothing to refuse
		{"ad:min", "", true, true}, // same
		{"admin", awkwardPassword, true, true},
		{"admin #1", "p$ss{word}", true, true},
		{"ad:min", "secret", true, false},
		{"ad:min", "secret", false, false},
		{"admin", "ab${HOME}cd", true, false},
		{"admin", "ab${x:y}cd", true, false},
		{"${USER}", "secret", true, false},
		{"admin", "ab${HOME}cd", false, true}, // never written to a go2rtc.yaml
	} {
		err := ValidateAPIAuth(c.user, c.pass, c.writesConfig)
		if (err == nil) != c.ok {
			t.Errorf("ValidateAPIAuth(%q, %q, %v) = %v, want ok=%v", c.user, c.pass, c.writesConfig, err, c.ok)
		}
		if err != nil && strings.Contains(err.Error(), c.pass) {
			t.Errorf("ValidateAPIAuth(%q, %q): error repeats the password: %v", c.user, c.pass, err)
		}
	}
}

func TestWriteConfig_Private(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "go2rtc.yaml")
	if err := os.WriteFile(p, []byte("old: true\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0644); err != nil { // beat the umask
		t.Fatal(err)
	}
	b := goldenBuilder()
	b.SetAPIAuth("admin", "apisecret")
	if err := b.WriteConfig(p); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0600 {
		t.Errorf("mode after overwriting a 0644 file = %v, want 0600", st.Mode().Perm())
	}
	if ReadableByOthers(p) {
		t.Error("ReadableByOthers = true for a 0600 file")
	}
	if os.Chmod(p, 0640); !ReadableByOthers(p) {
		t.Error("ReadableByOthers = false for a 0640 file")
	}
	os.Chmod(p, 0600)
	data, _ := os.ReadFile(p)
	var cfg Go2RTCConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil || cfg.API.Password != "apisecret" {
		t.Errorf("file not replaced (%v):\n%s", err, data)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("leftover files in config dir: %v", names)
	}
}

// TestWriteConfig_InPlace: the config is rewritten where it is, as
// before API auth existed, so layouts that can't take a rename keep
// working: a symlinked config stays a symlink, and a writable file in
// a directory the bridge can't write to (or a single-file bind mount)
// is still updated.
func TestWriteConfig_InPlace(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		real := filepath.Join(t.TempDir(), "real.yaml")
		if err := os.WriteFile(real, []byte("old: true\n"), 0644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(t.TempDir(), "go2rtc.yaml")
		if err := os.Symlink(real, link); err != nil {
			t.Skip("no symlinks here:", err)
		}
		if err := goldenBuilder().WriteConfig(link); err != nil {
			t.Fatal(err)
		}
		if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 {
			t.Errorf("config path is no longer a symlink: %v %v", st, err)
		}
		if data, _ := os.ReadFile(real); string(data) != todayYAML {
			t.Errorf("symlink target not updated:\n%s", data)
		}
	})
	t.Run("read-only directory", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores directory permissions")
		}
		dir := t.TempDir()
		p := filepath.Join(dir, "go2rtc.yaml")
		if err := os.WriteFile(p, []byte("old: true\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0755) })
		if err := goldenBuilder().WriteConfig(p); err != nil {
			t.Fatalf("WriteConfig with a read-only directory: %v", err)
		}
		if data, _ := os.ReadFile(p); string(data) != todayYAML {
			t.Errorf("file not updated:\n%s", data)
		}
		if st, _ := os.Stat(p); st.Mode().Perm() != 0600 {
			t.Errorf("mode = %v, want 0600", st.Mode().Perm())
		}
	})
}

// authRecorder is a go2rtc stand-in that answers every API call the
// client makes and records the Authorization header each one carried.
type authRecorder struct {
	mu   sync.Mutex
	seen map[string][][]string // "METHOD /path?query" → Authorization values of each request
}

func newAuthRecorder(t *testing.T) (*authRecorder, string) {
	a := &authRecorder{seen: map[string][][]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		key := r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery
		a.seen[key] = append(a.seen[key], r.Header.Values("Authorization"))
		a.mu.Unlock()
		switch {
		case r.URL.Path == "/api/streams" && r.Method == "GET" && r.URL.Query().Has("src"):
			json.NewEncoder(w).Encode(map[string]any{"producers": []any{}})
		case r.URL.Path == "/api/streams" && r.Method == "GET":
			json.NewEncoder(w).Encode(map[string]any{"cam": map[string]any{}})
		case r.URL.Path == "/api/frame.jpeg":
			w.Write([]byte{0xFF, 0xD8})
		}
	}))
	t.Cleanup(srv.Close)
	return a, srv.URL
}

func exerciseClient(t *testing.T, c *APIClient) {
	t.Helper()
	ctx := context.Background()
	if _, err := c.ListStreams(ctx); err != nil {
		t.Errorf("ListStreams: %v", err)
	}
	if err := c.AddStream(ctx, "cam", "wyze://x"); err != nil {
		t.Errorf("AddStream: %v", err)
	}
	if err := c.DeleteStream(ctx, "cam"); err != nil {
		t.Errorf("DeleteStream: %v", err)
	}
	if _, err := c.GetStreamInfo(ctx, "cam"); err != nil {
		t.Errorf("GetStreamInfo: %v", err)
	}
	if _, err := c.HasActiveProducer(ctx, "cam"); err != nil {
		t.Errorf("HasActiveProducer: %v", err)
	}
	if _, err := c.GetSnapshot(ctx, "cam"); err != nil {
		t.Errorf("GetSnapshot: %v", err)
	}
}

// wantCalls is every distinct request exerciseClient makes.
var wantCalls = []string{
	"GET /api/streams?",
	"PUT /api/streams?name=cam&src=wyze%3A%2F%2Fx",
	"DELETE /api/streams?src=cam",
	"GET /api/streams?src=cam",
	"GET /api/frame.jpeg?src=cam",
}

func TestAPIClient_BasicAuthOnEveryRequest(t *testing.T) {
	rec, url := newAuthRecorder(t)
	c := NewAPIClient(url, zerolog.Nop())
	c.SetBasicAuth("admin", awkwardPassword)
	exerciseClient(t, c)

	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("admin:"+awkwardPassword))
	if len(rec.seen) != len(wantCalls) {
		t.Errorf("saw %d distinct calls %v, want %d", len(rec.seen), rec.seen, len(wantCalls))
	}
	for _, call := range wantCalls {
		reqs, ok := rec.seen[call]
		if !ok {
			t.Errorf("%s: never made", call)
			continue
		}
		for _, got := range reqs {
			if len(got) != 1 || got[0] != want {
				t.Errorf("%s: Authorization %q, want exactly %q", call, got, want)
			}
		}
	}
	if u, p := c.BasicAuthCreds(); u != "admin" || p != awkwardPassword {
		t.Errorf("BasicAuthCreds = %q/%q", u, p)
	}
}

func TestAPIClient_NoAuthWhenUnsetOrHalfSet(t *testing.T) {
	for _, creds := range [][2]string{{"", ""}, {"admin", ""}, {"", "secret"}} {
		rec, url := newAuthRecorder(t)
		c := NewAPIClient(url, zerolog.Nop())
		c.SetBasicAuth(creds[0], creds[1])
		exerciseClient(t, c)
		for _, call := range wantCalls {
			reqs, ok := rec.seen[call]
			if !ok {
				t.Errorf("creds %q: %s never made", creds, call)
			}
			for _, got := range reqs {
				if len(got) != 0 {
					t.Errorf("creds %q: %s sent Authorization %q, want none", creds, call, got)
				}
			}
		}
		if u, p := c.BasicAuthCreds(); u != "" || p != "" {
			t.Errorf("creds %q: BasicAuthCreds = %q/%q, want empty", creds, u, p)
		}
	}
}

func TestManager_IsHealthySendsAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "admin" || p != awkwardPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte("{}"))
	}))
	t.Cleanup(srv.Close)

	m := NewManager("/nonexistent", "/tmp/x.yaml", zerolog.Nop())
	m.apiURL = srv.URL
	if m.IsHealthy(context.Background()) {
		t.Error("healthy without creds against a sign-in go2rtc")
	}
	m.SetBasicAuth("admin", awkwardPassword)
	if !m.IsHealthy(context.Background()) {
		t.Error("not healthy with the right creds")
	}
}
