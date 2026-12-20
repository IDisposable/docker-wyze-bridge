package wyzectl

import (
	"testing"

	"github.com/rs/zerolog"
)

func TestWakeURLs(t *testing.T) {
	c := NewClient("http://127.0.0.1:1984", zerolog.Nop())
	for _, tt := range []struct {
		c    *Client
		want string
	}{
		{c, "http://127.0.0.1:1984/api/wyze/spotlight?src=porch_tutk"},
		{c.Woken(), "http://127.0.0.1:1984/api/wyze/spotlight?src=porch_tutk&wake=1"},
		{c.ControlWoken(), "http://127.0.0.1:1984/api/wyze/spotlight?src=porch_tutk&wake=control"},
	} {
		if got := tt.c.url("spotlight", "porch_tutk"); got != tt.want {
			t.Errorf("url = %q, want %q", got, tt.want)
		}
	}
}
