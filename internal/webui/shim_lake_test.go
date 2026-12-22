package webui

import (
	"context"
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

func dialLakeShim(t *testing.T, f *fakeLake, path string, header http.Header) (*websocket.Conn, *http.Response) {
	t.Helper()
	srv, _ := testServer(t)
	injectCam(srv, "pan4", "HL_PAN4")
	f.closed = make(chan struct{})
	srv.lake = f
	srv.openLake = func(_ context.Context, _ *wyzeapi.LakeSession, sdp string, _ lake.Renewer, _ zerolog.Logger) (lakeSession, string, error) {
		f.offer = sdp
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
