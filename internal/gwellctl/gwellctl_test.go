package gwellctl

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

func TestReconnect(t *testing.T) {
	status, path := http.StatusNoContent, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path
		w.WriteHeader(status)
	}))
	defer srv.Close()
	c := New(0, nil)
	c.base = srv.URL
	if err := c.Reconnect(context.Background(), "AABB"); err != nil || path != "POST /stream/AABB/reconnect" {
		t.Fatalf("%q %v", path, err)
	}
	if err := c.Stop(context.Background(), "AABB"); err != nil || path != "POST /stream/AABB/stop" {
		t.Fatalf("%q %v", path, err)
	}
	status = http.StatusBadRequest
	if err := c.Reconnect(context.Background(), "AABB"); err == nil {
		t.Fatal("no error for a 400")
	}
}

func TestSetNightVision(t *testing.T) {
	var got struct {
		Mode   string `json:"mode"`
		Lenses int    `json:"lenses"`
	}
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		if got.Mode == "off" {
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = w.Write([]byte(`{"error":"write not confirmed by a read"}`))
			return
		}
		_, _ = w.Write([]byte(`{"before":0,"target":514,"value":514}`))
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	c := New(0, nil)
	c.base = "http://127.0.0.1:" + port

	if err := c.SetNightVision(context.Background(), "GW_DUO_AABB", 2, wyzectl.NightVisionOn); err != nil {
		t.Fatal(err)
	}
	if path != "PUT /control/GW_DUO_AABB/nightvision" || got.Mode != "on" || got.Lenses != 2 {
		t.Fatalf("%s %+v", path, got)
	}
	err := c.SetNightVision(context.Background(), "X", 1, wyzectl.NightVisionOff)
	if err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("err %v", err)
	}
	if err := c.SetNightVision(context.Background(), "X", 1, 9); err == nil {
		t.Fatal("bad mode sent")
	}
}

func TestMoves(t *testing.T) {
	var got string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.URL.Path + " " + string(b)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	c := New(0, nil)
	c.base = srv.URL
	ctx := context.Background()

	const path = "POST /control/AABB/ptz "
	for dir, want := range map[wyzectl.RotationDirection]string{
		wyzectl.RotationStop: "stop", wyzectl.RotationLeft: "left", wyzectl.RotationRight: "right",
		wyzectl.RotationUp: "up", wyzectl.RotationDown: "down",
	} {
		if err := c.RotateByAction(ctx, "AABB", dir, 5); err != nil || got != path+`{"direction":"`+want+`","step":0}` {
			t.Errorf("%s: %s %v", want, got, err)
		}
	}
	if err := c.Step(ctx, "AABB", wyzectl.RotationUp, 90); err != nil || got != path+`{"direction":"up","step":3}` {
		t.Errorf("step: %s %v", got, err)
	}
	if err := c.RotateByAction(ctx, "AABB", 9, 5); err == nil {
		t.Error("bad direction sent")
	}
	if err := c.QuickReply(ctx, "AABB", 2); err != nil || got != `POST /control/AABB/reply {"index":2}` {
		t.Errorf("reply: %s %v", got, err)
	}
	status = http.StatusConflict
	for name, err := range map[string]error{
		"step": c.Step(ctx, "AABB", wyzectl.RotationLeft, 5), "reply": c.QuickReply(ctx, "AABB", 0),
	} {
		if !errors.Is(err, wyzectl.ErrCameraOffline) {
			t.Errorf("%s with no stream: %v", name, err)
		}
	}
}

func TestStepSize(t *testing.T) {
	for _, tc := range []struct{ deg, wide, high int }{
		{1, 1, 1}, {5, 1, 1}, {15, 3, 2}, {30, 5, 3}, {90, 5, 3},
	} {
		if w, h := stepSize(tc.deg, 5), stepSize(tc.deg, 3); w != tc.wide || h != tc.high {
			t.Errorf("%d degrees: %d and %d, want %d and %d", tc.deg, w, h, tc.wide, tc.high)
		}
	}
}

func TestWaypoints(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.URL.Path + " " + string(b)
	}))
	defer srv.Close()
	list := []wyzeapi.Waypoint{{Horizontal: 10, Vertical: 20}, {Horizontal: 30, Vertical: 40, Home: true}}
	c := New(0, func(wyzeapi.CameraInfo) ([]wyzeapi.Waypoint, error) { return list, nil })
	c.base = srv.URL
	ctx := context.Background()
	lite, duo := wyzeapi.CameraInfo{Model: "GW_PANOG"}, wyzeapi.CameraInfo{Model: "GW_DUO"}

	if err := c.GoToPoint(ctx, "AABB", lite, 1); err != nil || got != `POST /control/AABB/ptz {"point":1,"x":10,"y":20}` {
		t.Errorf("point: %s %v", got, err)
	}
	if err := c.GoToPoint(ctx, "AABB", lite, 3); !errors.Is(err, wyzeapi.ErrNoWaypoint) {
		t.Errorf("point 3: %v", err)
	}
	if err := c.Home(ctx, "AABB", duo); err != nil || got != `POST /control/AABB/ptz {"point":2,"x":30,"y":40}` {
		t.Errorf("home: %s %v", got, err)
	}

	list = list[:1]
	got = ""
	if err := c.Home(ctx, "AABB", lite); !errors.Is(err, wyzeapi.ErrNoWaypoint) || got != "" {
		t.Errorf("home with none saved: %q %v", got, err)
	}
	if err := c.Home(ctx, "AABB", duo); err != nil || got != "POST /control/AABB/resetposition " {
		t.Errorf("reset: %q %v", got, err)
	}
}
