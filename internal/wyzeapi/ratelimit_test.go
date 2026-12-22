package wyzeapi

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func answer(status int, headers ...string) *http.Response {
	h := http.Header{}
	for i := 0; i < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(""))}
}

func pauseOf(l *rateLimits, u *url.URL, now time.Time) time.Duration {
	limit, _ := errors.AsType[*RateLimitError](l.check(u, now))
	if limit == nil {
		return 0
	}
	return limit.RetryAfter
}

func TestRateLimits_Observe(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	reset := now.Add(time.Hour).UTC().Format(time.UnixDate)
	u, _ := url.Parse("https://wyze.test/a")
	other, _ := url.Parse("https://wyze.test/b")
	for _, tt := range []struct {
		name        string
		resp        *http.Response
		refused     bool
		path, other time.Duration // pause after the answer, to the minute
	}{
		{"429", answer(429), true, time.Minute, time.Minute},
		{"429 with Retry-After", answer(429, "Retry-After", "300"), true, 5 * time.Minute, 5 * time.Minute},
		{"429 with a reset time", answer(429, "X-RateLimit-Reset-By", reset), true, time.Hour, time.Hour},
		{"503 with Retry-After", answer(503, "Retry-After", "120"), true, 2 * time.Minute, 2 * time.Minute},
		{"503", answer(503), false, 0, 0},
		{"few remain", answer(200, "X-RateLimit-Remaining", "9", "X-RateLimit-Reset-By", reset), false, time.Hour, 0},
		{"few remain, no time", answer(200, "X-RateLimit-Remaining", "0"), false, time.Minute, 0},
		{"many remain", answer(200, "X-RateLimit-Remaining", "200", "X-RateLimit-Limit", "300"), false, 0, 0},
		{"small limit, not used up", answer(200, "X-RateLimit-Remaining", "4", "X-RateLimit-Limit", "5"), false, 0, 0},
		{"no headers", answer(200), false, 0, 0},
	} {
		var l rateLimits
		err := l.observe(u, tt.resp, now)
		if _, refused := errors.AsType[*RateLimitError](err); refused != tt.refused {
			t.Errorf("%s: err = %v, want refused %v", tt.name, err, tt.refused)
		}
		for _, p := range []struct {
			u    *url.URL
			want time.Duration
		}{{u, tt.path}, {other, tt.other}} {
			if got := pauseOf(&l, p.u, now).Round(time.Minute); got != p.want {
				t.Errorf("%s: pause of %s = %v, want %v", tt.name, p.u.Path, got, p.want)
			}
		}
	}
}

func TestRateLimits_Doubles(t *testing.T) {
	u, _ := url.Parse("https://wyze.test/a")
	var l rateLimits
	now := time.Now()
	for i, want := range []time.Duration{1, 2, 4, 8, 15, 15} {
		_ = l.observe(u, answer(429), now)
		_ = l.observe(u, answer(429), now) // sent at the same time
		if got := pauseOf(&l, u, now); got != want*time.Minute {
			t.Errorf("429 number %d: pause %v, want %v", i+1, got, want*time.Minute)
		}
		now = now.Add(want * time.Minute)
	}
	_ = l.observe(u, answer(200), now)
	_ = l.observe(u, answer(429), now)
	if got := pauseOf(&l, u, now); got != time.Minute {
		t.Errorf("after a good answer: pause %v, want 1m", got)
	}
}

func TestClient_RateLimitStopsRequests(t *testing.T) {
	hits, status := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("X-RateLimit-Remaining", "3")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"code":"1","data":{"ok":true}}`))
	}))
	defer srv.Close()
	newClient := func() *Client {
		hits = 0
		return NewClient(Credentials{}, "v", zerolog.Nop())
	}

	// The answer that brings the warning is used.
	status = http.StatusOK
	c := newClient()
	if resp, err := c.postJSON(srv.URL+"/a", nil, map[string]any{}); err != nil || resp["ok"] != true {
		t.Errorf("answer with a warning: %v, %v", resp, err)
	}
	if _, err := c.postJSON(srv.URL+"/a", nil, map[string]any{}); !IsBackoff(err) || hits != 1 {
		t.Errorf("next request to the path: err %v, %d requests", err, hits)
	}
	if _, err := c.postRaw(srv.URL+"/b", nil, "{}"); err != nil || hits != 2 {
		t.Errorf("request to another path: err %v, %d requests", err, hits)
	}

	// A 429 stops each way to send a request.
	status = http.StatusTooManyRequests
	c = newClient()
	c.NewWyzeURL = srv.URL
	for range 2 {
		_, err := c.postJSON(srv.URL+"/a", nil, map[string]any{})
		_, rawErr := c.postRaw(srv.URL+"/b", nil, "{}")
		_, lakeErr := c.lakePost(t.Context(), &AuthState{AccessToken: "t"}, "/c", "app", map[string]any{})
		if !IsBackoff(err) || !IsBackoff(rawErr) || !IsBackoff(lakeErr) {
			t.Errorf("errors %v, %v, %v", err, rawErr, lakeErr)
		}
	}
	if hits != 1 {
		t.Errorf("%d requests during the pause, want 1", hits)
	}
}
