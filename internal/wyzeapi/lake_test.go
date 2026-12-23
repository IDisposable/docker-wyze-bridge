package wyzeapi

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func xxteaEncrypt(v []uint32, k [4]uint32) {
	n := len(v)
	z := v[n-1]
	var sum uint32
	for range 6 + 52/n {
		sum += xxteaDelta
		e := sum >> 2 & 3
		for p := range n {
			y := v[(p+1)%n]
			v[p] += xxteaMix(sum, y, z, k[uint32(p)&3^e])
			z = v[p]
		}
	}
}

func encryptLakeSecret(plain, token string) string {
	raw := make([]byte, (len(plain)+3)/4*4+4)
	copy(raw, plain)
	binary.LittleEndian.PutUint32(raw[len(raw)-4:], uint32(len(plain)))
	var key [16]byte
	copy(key[:], token)
	var k [4]uint32
	for i := range k {
		k[i] = binary.LittleEndian.Uint32(key[i*4:])
	}
	v := make([]uint32, len(raw)/4)
	for i := range v {
		v[i] = binary.LittleEndian.Uint32(raw[i*4:])
	}
	xxteaEncrypt(v, k)
	for i := range v {
		binary.LittleEndian.PutUint32(raw[i*4:], v[i])
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// Published XXTEA vectors: zero key and data, two words.
func TestXXTEAVector(t *testing.T) {
	v := []uint32{0x053704ab, 0x575d8c80}
	xxteaDecrypt(v, [4]uint32{})
	if v[0] != 0 || v[1] != 0 {
		t.Fatalf("got %08x", v)
	}
}

func TestDecryptLakeSecret(t *testing.T) {
	for _, plain := range []string{"a", "abcd", "ME_WCO3_0123456789ABCDEF01234567"} {
		got, err := decryptLakeSecret(encryptLakeSecret(plain, "synthetic-access-token"), "synthetic-access-token")
		if err != nil || got != plain {
			t.Errorf("got %q, %v; want %q", got, err, plain)
		}
	}
	enc := encryptLakeSecret("ME_WCO3_0123456789ABCDEF01234567", "synthetic-access-token")
	for name, tc := range map[string][2]string{
		"wrong key":  {enc, "another-access-token"},
		"not base64": {"!", "synthetic-access-token"},
		"bad length": {"AAAA", "synthetic-access-token"},
		"empty":      {"", "synthetic-access-token"},
	} {
		if _, err := decryptLakeSecret(tc[0], tc[1]); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestTokenUserID(t *testing.T) {
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"user_id":"user-1"}`))
	if got := tokenUserID("h." + claims + ".s"); got != "user-1" {
		t.Errorf("got %q", got)
	}
	for _, token := range []string{"", "opaque", "a.!.c"} {
		if got := tokenUserID(token); got != "" {
			t.Errorf("%q: got %q", token, got)
		}
	}
}

type lakeCall struct {
	path   string
	header http.Header
	body   map[string]any
}

// lakeCloud answers the Lake endpoints. The first expired requests get code
// 2001.
func lakeCloud(t *testing.T, token string, replies map[string]string, expired int) (*Client, *[]lakeCall) {
	t.Helper()
	calls := &[]lakeCall{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/user/login" {
			_, _ = io.WriteString(w, `{"access_token":"`+token+`","refresh_token":"r","user_id":"user-1"}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if got, want := r.Header.Get("signature2"), signLakeBody(r.Header.Get("access_token"), raw); got != want {
			t.Errorf("%s: signature %q, want %q", r.URL.Path, got, want)
		}
		call := lakeCall{path: r.URL.Path, header: r.Header}
		_ = json.Unmarshal(raw, &call.body)
		*calls = append(*calls, call)
		if len(*calls) <= expired {
			_, _ = io.WriteString(w, `{"code":2001,"msg":"expired"}`)
			return
		}
		_, _ = io.WriteString(w, replies[r.URL.Path])
	}))
	t.Cleanup(srv.Close)
	c := NewClient(Credentials{Email: "e", Password: "p", APIID: "i", APIKey: "k"}, "test", zerolog.Nop())
	c.AuthURL, c.WyzeURL, c.NewWyzeURL = srv.URL, srv.URL, srv.URL
	c.SetAuth(&AuthState{AccessToken: token, UserID: "user-1", ExpiresAt: time.Now().Add(time.Hour)})
	return c, calls
}

func lakeReplies(token string) map[string]string {
	salt := base64.StdEncoding.EncodeToString(make([]byte, 32))
	return map[string]string{
		"/v4/camera/get-streams": `{"code":"1","data":[{"provider":"lake","params":{"channel":"chan","encryption_mode":7,` +
			`"encryption_key":"` + encryptLakeSecret(strings.Repeat("k", 32), token) + `",` +
			`"encryption_salt":"` + encryptLakeSecret(salt, token) + `"}}]}`,
		"/v4/device/wakeup":          `{"code":"1"}`,
		"/v4/wcsa/create-connection": `{"code":1,"data":{"app_id":"app","rtc_token":"rtc","uid":12345}}`,
		"/v4/wcsa/renew-token":       `{"code":1,"data":{"rtc_token":"rtc2"}}`,
	}
}

func paths(calls []lakeCall) (out []string) {
	for _, c := range calls {
		out = append(out, c.path)
	}
	return out
}

func TestGetLakeSession(t *testing.T) {
	const token = "synthetic-access-token"
	streams, wakeup, connect := "/v4/camera/get-streams", "/v4/device/wakeup", "/v4/wcsa/create-connection"
	for _, tc := range []struct {
		model      string
		expired    int
		calls      []string
		resolution string
		sealed     bool
	}{
		{"HL_PAN4", 0, []string{streams, connect}, "2k", false},
		{"HL_BCP", 0, []string{streams, connect}, "2.5k", true},
		{"ME_WCO3", 0, []string{streams, wakeup, connect}, "2k", false},
		{"HL_PAN4", 1, []string{streams, streams, connect}, "2k", false},
	} {
		c, calls := lakeCloud(t, token, lakeReplies(token), tc.expired)
		s, err := c.GetLakeSession(context.Background(), "AABB", tc.model)
		if err != nil {
			t.Fatalf("%s: %v", tc.model, err)
		}
		if got := paths(*calls); !slices.Equal(got, tc.calls) {
			t.Errorf("%s: calls %v, want %v", tc.model, got, tc.calls)
		}
		if s.AppID != "app" || s.Channel != "chan" || s.Token != "rtc" || s.UID != 12345 || s.UserID != "user-1" ||
			s.Key != strings.Repeat("k", 32) || len(s.Salt) != 32 {
			t.Errorf("%s: session %+v", tc.model, s)
		}
		if s.Resolution != tc.resolution || s.Sealed != tc.sealed {
			t.Errorf("%s: resolution %q sealed %t", tc.model, s.Resolution, s.Sealed)
		}
	}
}

// The wakeup must name the uid that create-connection then uses.
func TestLakeWakeupUID(t *testing.T) {
	const token = "synthetic-access-token"
	replies := lakeReplies(token)
	replies["/v4/device/wakeup"] = `{"code":"3000","msg":"awake"}` // not fatal
	c, calls := lakeCloud(t, token, replies, 0)
	if _, err := c.GetLakeSession(context.Background(), "AABB", "ME_WCO3"); err != nil {
		t.Fatal(err)
	}
	params := (*calls)[1].body["params"].(map[string]any)
	if uid := getInt(params, "rtc_client_uid"); uid < 10000 || uid != getInt((*calls)[2].body, "uid") {
		t.Errorf("wakeup uid %d, connection uid %v", uid, (*calls)[2].body["uid"])
	}
	if params["user_id"] != "user-1" {
		t.Errorf("user_id %v", params["user_id"])
	}
}

func TestGetLakeSessionErrors(t *testing.T) {
	const token = "synthetic-access-token"
	for name, tc := range map[string]struct{ path, reply, want string }{
		"no stream":     {"/v4/camera/get-streams", `{"code":"1","data":[]}`, "no stream"},
		"other path":    {"/v4/camera/get-streams", `{"code":"1","data":[{"provider":"webrtc"}]}`, "not lake"},
		"encryption":    {"/v4/camera/get-streams", `{"code":"1","data":[{"provider":"lake","params":{"encryption_mode":1}}]}`, "encryption mode 1"},
		"off":           {"/v4/camera/get-streams", `{"code":"1","data":[{"provider":"lake","property":{"iot-device::iot-power":0}}]}`, "camera is off"},
		"asleep":        {"/v4/camera/get-streams", `{"code":"1","data":[{"provider":"lake","property":{"iot-device::iot-state":0,"iot-device::iot-power":1},"params":{"encryption_mode":1}}]}`, "encryption mode 1"},
		"refused":       {"/v4/wcsa/create-connection", `{"code":"3044","msg":"no"}`, "code=3044"},
		"no token":      {"/v4/wcsa/create-connection", `{"code":"1","data":{"app_id":"app"}}`, "incomplete"},
		"not JSON":      {"/v4/wcsa/create-connection", `<html>`, "no usable reply"},
		"other account": {"/v4/camera/get-streams", lakeReplies("another-access-token")["/v4/camera/get-streams"], "wrong key"},
	} {
		replies := lakeReplies(token)
		replies[tc.path] = tc.reply
		c, _ := lakeCloud(t, token, replies, 0)
		_, err := c.GetLakeSession(context.Background(), "AABB", "HL_PAN4")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", name, err, tc.want)
		}
	}
}

func TestRenewLakeToken(t *testing.T) {
	const token = "synthetic-access-token"
	c, calls := lakeCloud(t, token, lakeReplies(token), 0)
	got, err := c.RenewLakeToken(context.Background(), "AABB", "HL_PAN4", 12345)
	if err != nil || got != "rtc2" {
		t.Fatalf("got %q, %v", got, err)
	}
	if uid := getInt((*calls)[0].body, "uid"); uid != 12345 {
		t.Errorf("uid %d", uid)
	}
}
