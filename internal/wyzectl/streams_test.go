package wyzectl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"
)

func TestSetStreams(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.Query().Get("src") + " " + r.URL.Query().Get("wake")
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, zerolog.Nop())
	c.SetStreams(func(cam string) string {
		if cam == "coop" {
			return "coop_tutk"
		}
		return cam
	})
	ctx := context.Background()
	for _, tt := range []struct {
		name, want string
		call       func() error
	}{
		{"command", "POST coop_tutk control", func() error { return c.TakePhoto(ctx, "coop") }},
		{"woken command", "POST coop_tutk control", func() error { return c.Woken().TakePhoto(ctx, "coop") }},
		{"read does not wake", "GET coop_tutk ", func() error { _, err := c.GetPTZPosition(ctx, "coop"); return err }},
		{"woken read", "GET coop_tutk control", func() error { _, err := c.Woken().GetPTZPosition(ctx, "coop"); return err }},
		{"other camera", "POST yard ", func() error { return c.TakePhoto(ctx, "yard") }},
		{"other camera, woken", "POST yard 1", func() error { return c.Woken().TakePhoto(ctx, "yard") }},
	} {
		if err := tt.call(); err != nil || got != tt.want {
			t.Errorf("%s: %q, %v; want %q", tt.name, got, err, tt.want)
		}
	}
}
