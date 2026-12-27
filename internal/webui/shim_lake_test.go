package webui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/lake"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

type fakeLake struct {
	err    error
	run    func(ctx context.Context) error
	closed chan struct{}
	offer  string
	model  string
	audio  bool

	actions chan string
}

func (f *fakeLake) GetLakeSession(_ context.Context, _, model string) (*wyzeapi.LakeSession, error) {
	f.model = model
	return &wyzeapi.LakeSession{}, f.err
}

func (f *fakeLake) RenewLakeToken(context.Context, string, string, int) (string, error) {
	return "", nil
}

func (f *fakeLake) Run(ctx context.Context) error { return f.run(ctx) }
func (f *fakeLake) Close()                        { close(f.closed) }

func (f *fakeLake) Action(action string, params any) error {
	b, _ := json.Marshal(params)
	f.actions <- action + " " + string(b)
	return nil
}

func (f *fakeLake) SetProperty(name string, value any) error { return nil }

func dialLakeShim(t *testing.T, f *fakeLake, path string, header http.Header) (*websocket.Conn, *http.Response) {
	t.Helper()
	srv, _ := testServer(t)
	return dialLakeShimOn(t, srv, f, path, header)
}

func dialLakeShimOn(t *testing.T, srv *Server, f *fakeLake, path string, header http.Header) (*websocket.Conn, *http.Response) {
	t.Helper()
	injectCam(srv, "pan4", "HL_PAN4")
	f.closed = make(chan struct{})
	srv.lake = f
	srv.openLake = func(_ context.Context, params *wyzeapi.LakeSession, sdp string, _ lake.Renewer, _ zerolog.Logger) (lakeSession, string, error) {
		f.offer, f.audio = sdp, params.Audio
		return f, "the answer", nil
	}
	mux := http.NewServeMux()
	srv.registerRoutes(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+path, header)
	if err != nil {
		return nil, resp
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, resp
}

func exchangeLakeOffer(t *testing.T, conn *websocket.Conn) lakeMessage {
	t.Helper()
	if err := conn.WriteJSON(lakeMessage{Type: "webrtc/offer", Value: "the offer"}); err != nil {
		t.Fatal(err)
	}
	var m lakeMessage
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := conn.ReadJSON(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}

// go2rtc closes the websocket when the last viewer leaves.
func TestShimLakeEndsWithGo2rtc(t *testing.T) {
	f := &fakeLake{run: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	conn, _ := dialLakeShim(t, f, "/internal/wyze/lake/pan4", nil)
	if m := exchangeLakeOffer(t, conn); m.Type != "webrtc/answer" || m.Value != "the answer" {
		t.Fatalf("reply %+v", m)
	}
	if f.offer != "the offer" || f.model != "HL_PAN4" {
		t.Errorf("offer %q model %q", f.offer, f.model)
	}
	select {
	case <-f.closed:
		t.Fatal("session closed while go2rtc is connected")
	case <-time.After(50 * time.Millisecond):
	}
	_ = conn.Close()
	waitFor(t, f.closed, "session still open after go2rtc left")
}

func TestShimLakeAudioSetting(t *testing.T) {
	for _, on := range []bool{true, false} {
		srv, _ := testServer(t)
		f := &fakeLake{run: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
		conn, _ := dialLakeShimOn(t, srv, f, "/internal/wyze/lake/pan4", nil)
		srv.camMgr.GetCamera("pan4").SetAudioOn(on)
		exchangeLakeOffer(t, conn)
		if f.audio != on {
			t.Errorf("audio setting %t gave a session with audio %t", on, f.audio)
		}
	}
}

// Pan/tilt goes to the live session, and is refused with no session.
func TestLakePTZ(t *testing.T) {
	srv, _ := testServer(t)
	srv.lakeRemote = lake.NewRemote(func(wyzeapi.CameraInfo) ([]wyzeapi.Waypoint, error) {
		return []wyzeapi.Waypoint{{Horizontal: 7, Vertical: 8}}, nil
	})
	f := &fakeLake{
		run:     func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
		actions: make(chan string, 8),
	}
	conn, _ := dialLakeShimOn(t, srv, f, "/internal/wyze/lake/pan4", nil)
	post := func(method, body string) int {
		w := httptest.NewRecorder()
		srv.handleAPICameraAction(w, httptest.NewRequest(method, "/api/cameras/pan4/ptz", strings.NewReader(body)))
		return w.Code
	}
	if code := post("POST", `{"action":"move","direction":"left"}`); code != http.StatusConflict {
		t.Errorf("no session: %d, want 409", code)
	}
	exchangeLakeOffer(t, conn)
	deadline := time.Now().Add(5 * time.Second)
	for post("POST", `{"action":"move","direction":"stop"}`) != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("the session never took a command")
		}
		time.Sleep(5 * time.Millisecond)
	}
	<-f.actions
	for _, tc := range []struct {
		method, body string
		code         int
		want         []string
	}{
		{"POST", `{"action":"move","direction":"left","speed":5}`, 200, []string{`camera-position::move-position {"direction":"left","step":1000}`}},
		{"POST", `{"action":"step","direction":"up","degrees":1}`, 200, []string{`camera-position::move-position {"direction":"up","step":1000}`, `camera-position::stop-move-position {}`}},
		{"POST", `{"action":"point","point":1}`, 200, []string{`camera-position::set-position {"horizontal":7,"vertical":8}`}},
		{"POST", `{"action":"point","point":2}`, 404, nil},
		{"POST", `{"action":"step","direction":"stop"}`, 400, nil},
		{"POST", `{"action":"step","direction":"up","degrees":91}`, 400, nil},
		{"POST", `{"action":"move","direction":"in"}`, 400, nil},
		{"POST", `{"action":"home"}`, 200, []string{`camera-position::reset-position {}`}},
		{"POST", `{"action":"goto","vertical":1,"horizontal":1}`, 501, nil},
		{"POST", `{"action":"dance"}`, 400, nil},
		{"GET", ``, 405, nil},
	} {
		if code := post(tc.method, tc.body); code != tc.code {
			t.Errorf("%s %s: %d, want %d", tc.method, tc.body, code, tc.code)
		}
		for _, want := range tc.want {
			if got := <-f.actions; got != want {
				t.Errorf("%s: %s, want %s", tc.body, got, want)
			}
		}
		if len(f.actions) != 0 {
			t.Errorf("%s: extra action %s", tc.body, <-f.actions)
		}
	}
}

func TestRenderCamera_LakePTZ(t *testing.T) {
	srv, _ := testServer(t)
	injectCam(srv, "pan4", "HL_PAN4")
	w := httptest.NewRecorder()
	srv.handleCameraPage(w, httptest.NewRequest("GET", "/camera/pan4", nil))
	body := w.Body.String()
	for want, on := range map[string]bool{
		`data-dir="left"`: true, `"action":"point","point":4`: true, `>Waypoint<`: true,
		`data-ptz-home`: true, `class="ptz-speed"`: false, `data-property="pan_cruise"`: false,
	} {
		if strings.Contains(body, want) != on {
			t.Errorf("page has %s = %v, want %v", want, !on, on)
		}
	}
}

// The websocket closes with the Agora session, so go2rtc connects again.
func TestShimLakeEndsWithSession(t *testing.T) {
	end := make(chan struct{})
	f := &fakeLake{run: func(context.Context) error { <-end; return errors.New("camera left") }}
	conn, _ := dialLakeShim(t, f, "/internal/wyze/lake/pan4", nil)
	exchangeLakeOffer(t, conn)
	close(end)
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Error("the websocket is still open")
	}
	waitFor(t, f.closed, "session not closed")
}

func TestShimLakeError(t *testing.T) {
	f := &fakeLake{err: errors.New("camera is offline")}
	conn, _ := dialLakeShim(t, f, "/internal/wyze/lake/pan4", nil)
	if m := exchangeLakeOffer(t, conn); m.Type != "error" || m.Value != "camera is offline" {
		t.Errorf("reply %+v", m)
	}
}

func TestShimLakeRefuses(t *testing.T) {
	for _, tc := range []struct {
		path   string
		header http.Header
		status int
	}{
		{"/internal/wyze/lake/missing", nil, http.StatusNotFound},
		{"/internal/wyze/lake/", nil, http.StatusNotFound},
		{"/internal/wyze/lake/pan4", http.Header{"Origin": {"http://example.com"}}, http.StatusForbidden},
	} {
		conn, resp := dialLakeShim(t, &fakeLake{}, tc.path, tc.header)
		if conn != nil || resp == nil || resp.StatusCode != tc.status {
			t.Errorf("%s: response %v, want %d", tc.path, resp, tc.status)
		}
	}
}
