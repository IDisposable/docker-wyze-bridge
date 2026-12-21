package gwellctl

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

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
	c := New(0)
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
