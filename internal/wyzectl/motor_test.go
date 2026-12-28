package wyzectl

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// motorServer records the commands that arrive, as command and wake value.
type motorServer struct {
	mu     sync.Mutex
	got    []string
	status int
}

func (s *motorServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, path.Base(r.URL.Path)+r.URL.Query().Get("wake"))
	w.WriteHeader(s.status)
}

func (s *motorServer) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

func newMotorClient(t *testing.T, status int, repeats ...time.Duration) (*Client, *motorServer) {
	t.Helper()
	old := stopRepeats
	stopRepeats = repeats
	t.Cleanup(func() { stopRepeats = old })
	s := &motorServer{status: status}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c := NewClient(srv.URL, zerolog.Nop())
	c.SetInvert(NewInverter(func(string) Invert { return InvertNever }))
	return c, s
}

func TestStopIsRepeated(t *testing.T) {
	c, s := newMotorClient(t, http.StatusOK, time.Millisecond, time.Millisecond)
	if err := c.Woken().RotateByAction(context.Background(), "pan", RotationStop, 5); err != nil {
		t.Fatal(err)
	}
	want := []string{"rotate_action1", "rotate_action", "rotate_action"}
	for deadline := time.Now().Add(5 * time.Second); len(s.sent()) < len(want) && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := s.sent(); !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
}

func TestNewerMotorCommandEndsTheRepeats(t *testing.T) {
	ctx := context.Background()
	for name, move := range map[string]func(*Client) error{
		"rotate_action":  func(c *Client) error { return c.RotateByAction(ctx, "pan", RotationLeft, 5) },
		"rotate_degree":  func(c *Client) error { return c.RotateByDegree(ctx, "pan", 5, 0, 5) },
		"ptz_position":   func(c *Client) error { return c.SetPTZPosition(ctx, "pan", 10, 10) },
		"reset_rotation": func(c *Client) error { return c.ResetRotation(ctx, "pan") },
		"pan_cruise":     func(c *Client) error { return c.SetPanCruise(ctx, "pan", true) },
	} {
		t.Run(name, func(t *testing.T) {
			c, s := newMotorClient(t, http.StatusOK, 100*time.Millisecond)
			other := NewClient(c.baseURL, zerolog.Nop())
			other.SetInvert(c.invert)
			if err := c.RotateByAction(ctx, "pan", RotationStop, 5); err != nil {
				t.Fatal(err)
			}
			if err := move(other); err != nil {
				t.Fatal(err)
			}
			time.Sleep(200 * time.Millisecond)
			if got, want := s.sent(), []string{"rotate_action", name}; !slices.Equal(got, want) {
				t.Errorf("sent %v, want %v", got, want)
			}
		})
	}
}

func TestStepPosition(t *testing.T) {
	for _, tc := range []struct {
		v   uint8
		h   uint16
		dir RotationDirection
		wv  uint8
		wh  uint16
	}{
		{90, 180, RotationLeft, 90, 195},
		{90, 180, RotationRight, 90, 165},
		{90, 180, RotationUp, 75, 180},
		{90, 180, RotationDown, 105, 180},
		{5, 350, RotationUp, 0, 350},
		{175, 350, RotationDown, 180, 350},
		{90, 350, RotationLeft, 90, 359},
		{90, 5, RotationRight, 90, 0},
	} {
		v, h := stepPosition(PTZPosition{Vertical: tc.v, Horizontal: tc.h}, tc.dir, 15)
		if v != tc.wv || h != tc.wh {
			t.Errorf("%d,%d direction %d: %d,%d, want %d,%d", tc.v, tc.h, tc.dir, v, h, tc.wv, tc.wh)
		}
	}
}

func TestCommandToAnotherCameraKeepsTheRepeats(t *testing.T) {
	c, _ := newMotorClient(t, http.StatusOK)
	m := c.motor("pan")
	seq := m.next()
	if err := c.ResetRotation(context.Background(), "other"); err != nil {
		t.Fatal(err)
	}
	if !c.repeat(m, seq, "pan", "rotate_action", nil) {
		t.Error("the repeat was not sent")
	}
}

func TestFailedStopIsNotRepeated(t *testing.T) {
	c, s := newMotorClient(t, http.StatusBadGateway, time.Millisecond)
	if err := c.RotateByAction(context.Background(), "pan", RotationStop, 5); err == nil {
		t.Fatal("want an error")
	}
	time.Sleep(20 * time.Millisecond)
	if got := s.sent(); len(got) != 1 {
		t.Errorf("sent %v, want one stop", got)
	}
}
