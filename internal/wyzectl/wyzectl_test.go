package wyzectl

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

// wyzectl uses go2rtc's fork HTTP endpoints; every method must:
// (1) hit the right URL with `src=<cam>`, (2) send the right JSON body,
// (3) forward Basic auth when configured, (4) map 4xx/5xx into the
// typed errors.

type gotReq struct {
	method string
	path   string
	src    string
	body   string
	auth   string
}

func newRecorder(t *testing.T, status int, respBody string) (*httptest.Server, *[]gotReq) {
	t.Helper()
	var got []gotReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, gotReq{
			method: r.Method,
			path:   r.URL.Path,
			src:    r.URL.Query().Get("src"),
			body:   string(body),
			auth:   r.Header.Get("Authorization"),
		})
		w.WriteHeader(status)
		if respBody != "" {
			_, _ = w.Write([]byte(respBody))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func newClient(base string) *Client {
	return NewClient(base, zerolog.Nop())
}

// ── Method-per-endpoint routing ─────────────────────────────────────

func TestClient_MethodRouting(t *testing.T) {
	cases := []struct {
		name     string
		call     func(*Client) error
		wantPath string
		wantBody string
	}{
		{"spotlight on", func(c *Client) error { return c.SetSpotlight(context.Background(), "cam", true) },
			"/api/wyze/spotlight", `{"on":true}`},
		{"spotlight off", func(c *Client) error { return c.SetSpotlight(context.Background(), "cam", false) },
			"/api/wyze/spotlight", `{"on":false}`},
		{"ir_led on", func(c *Client) error { return c.SetIRLED(context.Background(), "cam", true) },
			"/api/wyze/ir_groups", `{"far":true,"near":false}`},
		{"ir_led off", func(c *Client) error { return c.SetIRLED(context.Background(), "cam", false) },
			"/api/wyze/ir_groups", `{"far":false,"near":false}`},
		{"night_trigger", func(c *Client) error { return c.SetNightTrigger(context.Background(), "cam", NightTriggerDusk) },
			"/api/wyze/night_trigger", `{"trigger":"dusk"}`},
		{"ir_range far", func(c *Client) error { return c.SetIRRange(context.Background(), "cam", IRRangeFar) },
			"/api/wyze/ir_groups", `{"far":true,"near":false}`},
		{"ir_range near", func(c *Client) error { return c.SetIRRange(context.Background(), "cam", IRRangeNear) },
			"/api/wyze/ir_groups", `{"far":false,"near":true}`},
		{"ir_range off", func(c *Client) error { return c.SetIRRange(context.Background(), "cam", IRRangeOff) },
			"/api/wyze/ir_groups", `{"far":false,"near":false}`},
		{"night_vision on", func(c *Client) error { return c.SetNightVision(context.Background(), "cam", NightVisionOn) },
			"/api/wyze/night_vision", `{"mode":1}`},
		{"night_vision off", func(c *Client) error { return c.SetNightVision(context.Background(), "cam", NightVisionOff) },
			"/api/wyze/night_vision", `{"mode":2}`},
		{"night_vision auto", func(c *Client) error { return c.SetNightVision(context.Background(), "cam", NightVisionAuto) },
			"/api/wyze/night_vision", `{"mode":3}`},
		{"siren on", func(c *Client) error { return c.SetSiren(context.Background(), "cam", true) },
			"/api/wyze/siren", `{"on":true}`},
		{"hor_flip", func(c *Client) error { return c.SetHorizontalFlip(context.Background(), "cam", true) },
			"/api/wyze/hor_flip", `{"on":true}`},
		{"ver_flip", func(c *Client) error { return c.SetVerticalFlip(context.Background(), "cam", true) },
			"/api/wyze/ver_flip", `{"on":true}`},
		{"status_light", func(c *Client) error { return c.SetStatusLight(context.Background(), "cam", true) },
			"/api/wyze/status_light", `{"on":true}`},
		{"motion_tagging", func(c *Client) error { return c.SetMotionTagging(context.Background(), "cam", false) },
			"/api/wyze/motion_tagging", `{"on":false}`},
		{"bitrate", func(c *Client) error { return c.SetBitrate(context.Background(), "cam", 1000) },
			"/api/wyze/bitrate", `{"value":1000}`},
		{"fps", func(c *Client) error { return c.SetFPS(context.Background(), "cam", 30) },
			"/api/wyze/fps", `{"value":30}`},
		{"record_sound", func(c *Client) error { return c.SetSwitch(context.Background(), "cam", "record_sound", false) },
			"/api/wyze/record_sound", `{"on":false}`},
		{"motion_sensitivity", func(c *Client) error { return c.SetPercent(context.Background(), "cam", "motion_sensitivity", 40) },
			"/api/wyze/motion_sensitivity", `{"value":40}`},
		{"light", func(c *Client) error {
			n := 60
			return c.SetLight(context.Background(), "cam", LightInfo{Brightness: &n})
		}, "/api/wyze/light", `{"brightness":60}`},
		{"take_photo", func(c *Client) error { return c.TakePhoto(context.Background(), "cam") },
			"/api/wyze/take_photo", ""},
		{"rotate_action left @ 50",
			func(c *Client) error { return c.RotateByAction(context.Background(), "cam", RotationLeft, 50) },
			"/api/wyze/rotate_action", `{"direction":1,"Dir":1,"speed":50}`},
		{"rotate_action stop",
			func(c *Client) error { return c.RotateByAction(context.Background(), "cam", RotationStop, 5) },
			"/api/wyze/rotate_action", `{"direction":0,"Dir":0,"speed":5}`},
		{"reset_rotation",
			func(c *Client) error { return c.ResetRotation(context.Background(), "cam") },
			"/api/wyze/reset_rotation", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, got := newRecorder(t, http.StatusOK, "")
			c := newClient(srv.URL)
			if err := tc.call(c); err != nil {
				t.Fatalf("call: %v", err)
			}
			if len(*got) != 1 {
				t.Fatalf("expected 1 request, got %d", len(*got))
			}
			r := (*got)[0]
			if r.method != "POST" {
				t.Errorf("method = %q, want POST", r.method)
			}
			if r.path != tc.wantPath {
				t.Errorf("path = %q, want %q", r.path, tc.wantPath)
			}
			if r.src != "cam" {
				t.Errorf("src = %q, want cam", r.src)
			}
			if r.body != tc.wantBody {
				t.Errorf("body = %q, want %q", r.body, tc.wantBody)
			}
		})
	}
}

func TestClient_RotateByDegree_EncodesInt16(t *testing.T) {
	srv, got := newRecorder(t, http.StatusOK, "")
	c := newClient(srv.URL)
	if err := c.RotateByDegree(context.Background(), "cam", -30, 15, 60); err != nil {
		t.Fatalf("call: %v", err)
	}
	if len(*got) != 1 {
		t.Fatalf("requests = %d", len(*got))
	}
	// JSON marshals int16 as numbers, no wire-format encoding at this layer;
	// the fork's Go handler receives them as int16 via json.Unmarshal.
	var body map[string]int
	if err := json.Unmarshal([]byte((*got)[0].body), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body["h"] != -30 || body["v"] != 15 || body["speed"] != 60 {
		t.Errorf("body = %+v", body)
	}
}

func TestClient_RotateByDegree_RejectsFirmwareVLimit(t *testing.T) {
	// Firmware issue #862: vertical byte-range limit is int8 (-128..127)
	// even though the wire format nominally allocates int16. Reject
	// client-side.
	srv, got := newRecorder(t, http.StatusOK, "")
	c := newClient(srv.URL)
	if err := c.RotateByDegree(context.Background(), "cam", 0, 200, 50); err == nil {
		t.Fatal("expected out-of-range error for vDeg=200")
	}
	if err := c.RotateByDegree(context.Background(), "cam", 0, -200, 50); err == nil {
		t.Fatal("expected out-of-range error for vDeg=-200")
	}
	if len(*got) != 0 {
		t.Errorf("expected zero requests to be sent, got %d", len(*got))
	}
}

func TestClient_SetPTZPosition_ClampsRange(t *testing.T) {
	// K11018 payload uses uint8 vertical and uint16 horizontal. Widest
	// observed ranges: vertical 0-180 (HL_PAN3), horizontal 0-359.
	srv, got := newRecorder(t, http.StatusOK, "")
	c := newClient(srv.URL)
	if err := c.SetPTZPosition(context.Background(), "cam", 181, 0); err == nil {
		t.Fatal("expected error for vertical=181")
	}
	if err := c.SetPTZPosition(context.Background(), "cam", 0, 360); err == nil {
		t.Fatal("expected error for horizontal=360")
	}
	if len(*got) != 0 {
		t.Errorf("expected zero requests to be sent, got %d", len(*got))
	}

	if err := c.SetPTZPosition(context.Background(), "cam", 20, 175); err != nil {
		t.Fatalf("valid call: %v", err)
	}
	if len(*got) != 1 {
		t.Fatalf("expected 1 request, got %d", len(*got))
	}
	// Verify {"h":175,"v":20} — timestamp is injected by the fork's HTTP
	// handler, not by us.
	body := (*got)[0].body
	if !strings.Contains(body, `"v":20`) || !strings.Contains(body, `"h":175`) ||
		!strings.Contains(body, `"Vertical":20`) || !strings.Contains(body, `"Horizontal":175`) {
		t.Errorf("body = %q", body)
	}
}

// ── Basic auth ──────────────────────────────────────────────────────

func TestClient_BasicAuth_AttachedWhenConfigured(t *testing.T) {
	srv, got := newRecorder(t, http.StatusOK, "")
	c := newClient(srv.URL)
	c.SetBasicAuth("admin", "hunter2")

	_ = c.SetSpotlight(context.Background(), "cam", true)

	if len(*got) != 1 {
		t.Fatalf("requests = %d", len(*got))
	}
	// "admin:hunter2" → "YWRtaW46aHVudGVyMg=="
	want := "Basic YWRtaW46aHVudGVyMg=="
	if (*got)[0].auth != want {
		t.Errorf("Authorization = %q, want %q", (*got)[0].auth, want)
	}
}

func TestClient_BasicAuth_OmittedByDefault(t *testing.T) {
	srv, got := newRecorder(t, http.StatusOK, "")
	c := newClient(srv.URL)
	_ = c.SetSpotlight(context.Background(), "cam", true)

	if (*got)[0].auth != "" {
		t.Errorf("Authorization = %q, want empty", (*got)[0].auth)
	}
}

func TestClient_BasicAuth_HalfSetIsNoOp(t *testing.T) {
	// Both fields must be set for auth to fire — mirrors the
	// go2rtcmgr.APIClient behavior so a partially-configured operator
	// doesn't get locked out.
	srv, got := newRecorder(t, http.StatusOK, "")
	c := newClient(srv.URL)
	c.SetBasicAuth("admin", "") // password missing
	_ = c.SetSpotlight(context.Background(), "cam", true)
	if (*got)[0].auth != "" {
		t.Errorf("half-set auth leaked: %q", (*got)[0].auth)
	}
}

// ── Error mapping ───────────────────────────────────────────────────

func TestClient_404_CameraOffline(t *testing.T) {
	// go2rtc emits a body containing "src" or "camera" when the stream
	// lookup fails.
	srv, _ := newRecorder(t, http.StatusNotFound, `{"error":"src not found"}`)
	c := newClient(srv.URL)
	err := c.SetSpotlight(context.Background(), "cam", true)
	if err != ErrCameraOffline {
		t.Errorf("err = %v, want ErrCameraOffline", err)
	}
}

func TestClient_502_ClosedSession_CameraOffline(t *testing.T) {
	srv, _ := newRecorder(t, http.StatusBadGateway, "write udp 0.0.0.0:1->192.168.1.2:3: use of closed network connection\n")
	c := newClient(srv.URL)
	if _, err := c.GetParams(context.Background(), "cam"); err != ErrCameraOffline {
		t.Errorf("err = %v, want ErrCameraOffline", err)
	}
	srv, _ = newRecorder(t, http.StatusBadGateway, "timeout")
	c = newClient(srv.URL)
	if _, err := c.GetParams(context.Background(), "cam"); err == nil || errors.Is(err, ErrCameraOffline) {
		t.Errorf("err = %v, want a plain 502 error", err)
	}
}

func TestSetIRLED_OneIRGroup(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.URL.Path+" "+string(b))
		if r.URL.Path == "/api/wyze/ir_groups" {
			http.Error(w, "not supported", http.StatusNotImplemented)
		}
	}))
	t.Cleanup(srv.Close)
	c := newClient(srv.URL)
	for _, on := range []bool{true, false} {
		if err := c.SetIRLED(context.Background(), "cam", on); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		`/api/wyze/ir_groups {"far":true,"near":false}`,
		`/api/wyze/ir_led {"mode":1}`,
		`/api/wyze/ir_led {"mode":2}`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("requests %q\nwant %q", got, want)
	}
}

func TestGetNightTrigger(t *testing.T) {
	ctx := context.Background()
	srv, got := newRecorder(t, http.StatusOK, `{"trigger":"dark"}`)
	if v, err := newClient(srv.URL).GetNightTrigger(ctx, "cam"); err != nil || v != NightTriggerDark || len(*got) != 1 {
		t.Errorf("GetNightTrigger = %q, %v, %d requests", v, err, len(*got))
	}

	// A camera without the setting is asked once, and still asked for
	// its IR range.
	srv, got = newRecorder(t, http.StatusNotImplemented, "not supported")
	c := newClient(srv.URL)
	for range 3 {
		if _, err := c.GetNightTrigger(ctx, "cam"); err == nil {
			t.Error("err = nil, want error")
		}
	}
	_, _ = c.GetIRRange(ctx, "cam")
	if len(*got) != 2 {
		t.Errorf("%d requests, want 2", len(*got))
	}
}

func TestGetIRRange(t *testing.T) {
	ctx := context.Background()
	for body, want := range map[string]IRRange{
		`{"far":true,"near":true}`:   IRRangeFar,
		`{"far":true,"near":false}`:  IRRangeFar,
		`{"far":false,"near":true}`:  IRRangeNear,
		`{"far":false,"near":false}`: IRRangeOff,
	} {
		srv, _ := newRecorder(t, http.StatusOK, body)
		if got, err := newClient(srv.URL).GetIRRange(ctx, "cam"); err != nil || got != want {
			t.Errorf("%s = %q, %v, want %q", body, got, err, want)
		}
	}

	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   int // requests from 5 calls
	}{
		{"no answer", http.StatusBadGateway, "timeout", optionalTries},
		{"one IR group", http.StatusNotImplemented, "not supported", 1},
		{"go2rtc without the endpoint", http.StatusNotFound, "404 page not found", 1},
		{"no session", http.StatusNotFound, "src not found", 5},
	} {
		srv, got := newRecorder(t, tt.status, tt.body)
		c := newClient(srv.URL)
		for _, cl := range []*Client{c, c, c, c, c.Woken()} {
			if _, err := cl.GetIRRange(ctx, "cam"); err == nil {
				t.Errorf("%s: err = nil, want error", tt.name)
			}
		}
		if len(*got) != tt.want {
			t.Errorf("%s: %d requests, want %d", tt.name, len(*got), tt.want)
		}
		_, _ = c.GetIRRange(ctx, "other")
		if len(*got) != tt.want+1 {
			t.Errorf("%s: another camera was not asked", tt.name)
		}
	}
}

func TestClient_404_ControlNotSupported(t *testing.T) {
	// Bare net/http mux 404 (unknown endpoint) — body is "404 page not
	// found" without our sentinel words.
	srv, _ := newRecorder(t, http.StatusNotFound, "404 page not found")
	c := newClient(srv.URL)
	err := c.SetSpotlight(context.Background(), "cam", true)
	if err != ErrControlNotSupported {
		t.Errorf("err = %v, want ErrControlNotSupported", err)
	}
}

func TestClient_5xx_SurfacesRawError(t *testing.T) {
	srv, _ := newRecorder(t, http.StatusInternalServerError, "boom")
	c := newClient(srv.URL)
	err := c.SetSpotlight(context.Background(), "cam", true)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v, want to contain 500 and boom", err)
	}
}

func TestClient_EmptyCameraName_Rejected(t *testing.T) {
	c := newClient("http://irrelevant")
	if err := c.SetSpotlight(context.Background(), "", true); err == nil {
		t.Error("expected error for empty camera name")
	}
}

// ── Parsers ─────────────────────────────────────────────────────────

func TestParseNightVisionMode(t *testing.T) {
	cases := []struct {
		in     string
		want   NightVisionMode
		wantOK bool
	}{
		{"on", NightVisionOn, true},
		{"ON", NightVisionOn, true},
		{"1", NightVisionOn, true},
		{"off", NightVisionOff, true},
		{"2", NightVisionOff, true},
		{"auto", NightVisionAuto, true},
		{"AUTO", NightVisionAuto, true},
		{"3", NightVisionAuto, true},
		{"", 0, false},
		{"garbled", 0, false},
		{"0", 0, false}, // 0 is not a valid NV mode in wyzecam
		{"4", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got, ok := ParseNightVisionMode(tc.in)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("got (%v, %v), want (%v, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestNightVisionMode_String(t *testing.T) {
	cases := map[NightVisionMode]string{
		NightVisionOn:       "on",
		NightVisionOff:      "off",
		NightVisionAuto:     "auto",
		NightVisionMode(99): "unknown",
	}
	for m, want := range cases {
		if got := m.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", m, got, want)
		}
	}
}

func TestParseRotationDirection(t *testing.T) {
	cases := map[string]RotationDirection{"left": RotationLeft, "RIGHT": RotationRight, " up ": RotationUp, "down": RotationDown, "stop": RotationStop}
	for in, want := range cases {
		got, ok := ParseRotationDirection(in)
		if !ok || got != want {
			t.Errorf("ParseRotationDirection(%q) = %v,%v want %v", in, got, ok, want)
		}
	}
	if _, ok := ParseRotationDirection("sideways"); ok {
		t.Error("expected ok=false for unknown direction")
	}
}

func TestClient_RotateByAction_RejectsUnknownDirection(t *testing.T) {
	srv, got := newRecorder(t, http.StatusOK, "")
	c := newClient(srv.URL)
	if err := c.RotateByAction(context.Background(), "cam", RotationDirection(9), 5); err == nil {
		t.Fatal("expected error")
	}
	if len(*got) != 0 {
		t.Errorf("expected no request, got %d", len(*got))
	}
}

func TestClient_GetPTZPosition(t *testing.T) {
	srv, got := newRecorder(t, http.StatusOK, `{"vertical":90,"horizontal":180}`)
	c := newClient(srv.URL)
	c.SetBasicAuth("u", "p")
	pos, err := c.GetPTZPosition(context.Background(), "cam")
	if err != nil {
		t.Fatalf("GetPTZPosition: %v", err)
	}
	if pos.Vertical != 90 || pos.Horizontal != 180 {
		t.Errorf("pos = %+v", pos)
	}
	r := (*got)[0]
	if r.method != "GET" || r.path != "/api/wyze/ptz_state" || r.src != "cam" || r.auth == "" {
		t.Errorf("request = %+v", r)
	}
}

func TestClient_GetPTZPosition_Offline(t *testing.T) {
	srv, _ := newRecorder(t, http.StatusNotFound, `stream "cam" has no active wyze camera`)
	c := newClient(srv.URL)
	if _, err := c.GetPTZPosition(context.Background(), "cam"); !errors.Is(err, ErrCameraOffline) {
		t.Errorf("err = %v, want ErrCameraOffline", err)
	}
}

func TestClient_CruisePoints(t *testing.T) {
	srv, got := newRecorder(t, http.StatusOK, `{"points":[{"vertical":10,"horizontal":90,"time":10}]}`)
	c := newClient(srv.URL)
	points, err := c.GetCruisePoints(context.Background(), "cam")
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 1 || points[0] != (CruisePoint{Vertical: 10, Horizontal: 90, Time: 10}) {
		t.Errorf("points = %+v", points)
	}
	if err := c.SetCruisePoints(context.Background(), "cam", nil); err != nil {
		t.Fatal(err)
	}
	get, set := (*got)[0], (*got)[1]
	if get.method != "GET" || get.path != "/api/wyze/cruise_points" || get.src != "cam" {
		t.Errorf("get = %+v", get)
	}
	if set.method != "POST" || set.path != "/api/wyze/cruise_points" || set.body != `{"points":[]}` {
		t.Errorf("set = %+v", set)
	}
}

func TestGetCard(t *testing.T) {
	ctx := context.Background()
	srv, got := newRecorder(t, http.StatusOK, `{"status":1,"capacity":121866,"free":4131}`)
	card, err := newClient(srv.URL).GetCard(ctx, "cam")
	if err != nil || card.State() != "ready" || card.UsedPercent() == nil || *card.UsedPercent() != 96 {
		t.Fatalf("card = %+v, %v", card, err)
	}
	if (*got)[0].method != "GET" || (*got)[0].path != "/api/wyze/card" || (*got)[0].src != "cam" {
		t.Errorf("request = %+v", (*got)[0])
	}

	// A camera with no card report, and a go2rtc without the endpoint.
	for _, tt := range []struct {
		status int
		body   string
	}{
		{http.StatusNotImplemented, "not supported"},
		{http.StatusNotFound, "404 page not found"},
	} {
		srv, _ := newRecorder(t, tt.status, tt.body)
		c := newClient(srv.URL)
		_, _ = c.GetCard(ctx, "cam")
		if _, err := c.GetCard(ctx, "cam"); !errors.Is(err, ErrNoCard) {
			t.Errorf("status %d: second read = %v, want ErrNoCard", tt.status, err)
		}
	}
	for _, card := range []Card{{Status: 2}, {Status: 1}, {Status: 1, Capacity: 10, Free: 20}, {Status: 7, Capacity: 10}} {
		if p := card.UsedPercent(); p != nil {
			t.Errorf("%+v: used %d%%, want none", card, *p)
		}
	}
}
