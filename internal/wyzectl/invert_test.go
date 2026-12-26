package wyzectl

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestRotateFollowsFlip(t *testing.T) {
	var params string // "" is a camera that does not answer
	var sent RotationDirection
	reads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/params"):
			reads++
			if params == "" {
				http.Error(w, "timeout", http.StatusBadGateway)
				return
			}
			fmt.Fprint(w, params)
		case strings.HasSuffix(r.URL.Path, "/rotate_action"):
			var body struct{ Direction RotationDirection }
			_ = json.NewDecoder(r.Body).Decode(&body)
			sent = body.Direction
		}
	}))
	defer srv.Close()

	const (
		upright = `{"6":1,"7":1}`
		turned  = `{"6":2,"7":2}`
		mirror  = `{"6":2,"7":1}`
	)
	for _, tc := range []struct {
		rule     Invert
		params   string
		dir      RotationDirection
		want     RotationDirection
		mustRead bool
	}{
		{InvertNever, upright, RotationLeft, RotationLeft, false},
		{InvertAlways, turned, RotationLeft, RotationRight, false},
		{InvertAlways, turned, RotationUp, RotationDown, false},
		{InvertUnflipped, upright, RotationLeft, RotationRight, true},
		{InvertUnflipped, upright, RotationDown, RotationUp, true},
		{InvertUnflipped, turned, RotationLeft, RotationLeft, true},
		{InvertUnflipped, turned, RotationUp, RotationUp, true},
		{InvertUnflipped, mirror, RotationLeft, RotationLeft, true},
		{InvertUnflipped, mirror, RotationUp, RotationDown, true},
		{InvertUnflipped, "", RotationUp, RotationDown, true},
		{InvertFlipped, upright, RotationRight, RotationRight, true},
		{InvertFlipped, turned, RotationRight, RotationLeft, true},
		{InvertUnflipped, upright, RotationStop, RotationStop, false},
	} {
		c := NewClient(srv.URL, zerolog.Nop())
		c.SetInvert(NewInverter(func(string) Invert { return tc.rule }))
		params, reads = tc.params, 0
		if err := c.RotateByAction(context.Background(), "pan", tc.dir, 5); err != nil {
			t.Fatal(err)
		}
		if sent != tc.want || (reads > 0) != tc.mustRead {
			t.Errorf("rule %d params %s: %d sent as %d after %d reads, want %d", tc.rule, tc.params, tc.dir, sent, reads, tc.want)
		}
	}
}

// A camera that was offline is asked again at the next move.
func TestFlipOfAnOfflineCameraIsNotKept(t *testing.T) {
	online := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !online {
			http.Error(w, "camera offline", http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"6":2,"7":2}`)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, zerolog.Nop())
	c.SetInvert(NewInverter(func(string) Invert { return InvertUnflipped }))
	c.PTZSwap(context.Background(), "pan")
	online = true
	if s := c.PTZSwap(context.Background(), "pan"); s.Horizontal || s.Vertical {
		t.Errorf("swap %+v, want none for a camera that hangs upside down", s)
	}
}

func TestFlipIsReadAgainAfterAChange(t *testing.T) {
	params, reads := `{"6":1,"7":1}`, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/params") {
			reads++
			fmt.Fprint(w, params)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, zerolog.Nop())
	inv := NewInverter(func(string) Invert { return InvertUnflipped })
	c.SetInvert(inv)
	other := NewClient(srv.URL, zerolog.Nop())
	other.SetInvert(inv)
	ctx := context.Background()
	c.PTZSwap(ctx, "pan")
	if s := c.Woken().PTZSwap(ctx, "pan"); !s.Horizontal || !s.Vertical || reads != 1 {
		t.Errorf("swap %+v after %d reads", s, reads)
	}
	params = `{"6":2,"7":1}`
	if err := other.SetHorizontalFlip(ctx, "pan", true); err != nil {
		t.Fatal(err)
	}
	if s := c.PTZSwap(ctx, "pan"); s.Horizontal || !s.Vertical || reads != 2 {
		t.Errorf("after the flip: swap %+v, %d reads", s, reads)
	}
}
