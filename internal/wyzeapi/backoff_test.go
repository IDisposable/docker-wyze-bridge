package wyzeapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func authTestClient(url string) *Client {
	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.AuthURL = url
	c.WyzeURL = url + "/app"
	return c
}

func TestLoginPause_Doubles(t *testing.T) {
	now := time.Now()
	var p loginPause
	for i, want := range []time.Duration{
		30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute,
	} {
		if got := p.failed(now, errors.New("no")); got != want {
			t.Errorf("failure %d: wait %v, want %v", i+1, got, want)
		}
	}
	if p.check(now) == nil {
		t.Error("no pause after a failure")
	}
	if err := p.check(now.Add(loginPauseMax)); err != nil {
		t.Errorf("still paused after the wait: %v", err)
	}
}

func TestLoginPause_Kinds(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want time.Duration
	}{
		{"rate limit", &RateLimitError{}, rateLimitPause},
		{"rate limit with a time", &RateLimitError{RetryAfter: time.Hour}, time.Hour},
		{"rate limit with a long time", &RateLimitError{RetryAfter: 1000 * time.Hour}, rateLimitPauseMax},
		{"no reply", classifyNetworkError(errors.New("refused")), 0},
	} {
		var p loginPause
		if got := p.failed(time.Now(), tt.err); got != tt.want {
			t.Errorf("%s: wait %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	for v, want := range map[string]time.Duration{"": 0, "x": 0, "-5": 0, "120": 2 * time.Minute, "99999999999": rateLimitPauseMax} {
		if got := retryAfter(v); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", v, got, want)
		}
	}
	date := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	if got := retryAfter(date); got < 59*time.Minute || got > time.Hour {
		t.Errorf("retryAfter(date) = %v, want about 1h", got)
	}
}

func TestEnsureAuth_PausesAfterFailure(t *testing.T) {
	var logins, failures, recoveries atomic.Int32
	var ok atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logins.Add(1)
		if !ok.Load() {
			json.NewEncoder(w).Encode(map[string]any{"code": "1001", "msg": "bad"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"code": "1", "data": map[string]any{"access_token": "t"}})
	}))
	defer srv.Close()
	c := authTestClient(srv.URL)
	c.SetAuthObserver(func(error) { failures.Add(1) }, func() { recoveries.Add(1) })

	if err := c.EnsureAuth(); err == nil || IsBackoff(err) {
		t.Fatalf("first EnsureAuth = %v, want the login failure", err)
	}
	for range 5 {
		if err := c.EnsureAuth(); !IsBackoff(err) {
			t.Fatalf("EnsureAuth = %v, want a paused login", err)
		}
		if err := c.forceRelogin(""); !IsBackoff(err) {
			t.Fatalf("forceRelogin = %v, want a paused login", err)
		}
	}
	if logins.Load() != 1 || failures.Load() != 1 {
		t.Errorf("logins = %d, failures = %d, want 1 and 1", logins.Load(), failures.Load())
	}

	ok.Store(true)
	c.pause.until = time.Now()
	if err := c.EnsureAuth(); err != nil {
		t.Fatalf("EnsureAuth after the pause: %v", err)
	}
	if c.pause.fails != 0 || recoveries.Load() != 1 {
		t.Errorf("fails = %d, recoveries = %d, want 0 and 1", c.pause.fails, recoveries.Load())
	}
}

func TestEnsureAuth_RateLimitedRefreshDoesNotLogIn(t *testing.T) {
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/user/login" {
			logins.Add(1)
		}
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte("<html>slow down</html>"))
	}))
	defer srv.Close()
	c := authTestClient(srv.URL)
	c.SetAuth(&AuthState{AccessToken: "old", RefreshToken: "ref", ExpiresAt: time.Now().Add(-time.Hour)})

	limit, ok := errors.AsType[*RateLimitError](c.EnsureAuth())
	if !ok || limit.RetryAfter != time.Hour {
		t.Fatalf("EnsureAuth = %v, want a rate limit of 1h", limit)
	}
	if left := time.Until(c.pause.until); left < 59*time.Minute {
		t.Errorf("pause = %v, want about 1h", left)
	}
	if logins.Load() != 0 {
		t.Errorf("logins = %d, want 0", logins.Load())
	}
}
