package wyzeapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestEnsureAuth_CoalescesConcurrentRefreshes(t *testing.T) {
	var refreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/user/refresh_token" {
			refreshCalls.Add(1)
			time.Sleep(30 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{
					"access_token":  "refreshed_tok",
					"refresh_token": "refreshed_ref",
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.WyzeURL = srv.URL + "/app"
	c.SetAuth(&AuthState{
		AccessToken:  "old_tok",
		RefreshToken: "old_ref",
		PhoneID:      "ph-1",
		ExpiresAt:    time.Now().Add(-1 * time.Minute),
	})

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = c.Auth()
			errs <- c.EnsureAuth()
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("EnsureAuth failed: %v", err)
		}
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Errorf("refresh_token called %d times across %d concurrent callers, want 1", got, workers)
	}
	if got := c.Auth().AccessToken; got != "refreshed_tok" {
		t.Errorf("AccessToken = %q, want refreshed_tok", got)
	}
}

func TestEnsureAuth_FailedRefreshAndLoginPreservesNonNilAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": "1000", "msg": "cloud error"})
	}))
	defer srv.Close()

	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.AuthURL = srv.URL
	c.WyzeURL = srv.URL + "/app"
	c.SetAuth(&AuthState{
		AccessToken:  "stale_tok",
		RefreshToken: "stale_ref",
		PhoneID:      "ph-1",
		ExpiresAt:    time.Now().Add(-1 * time.Minute),
	})

	// Concurrent readers must never observe a nil auth or panic while
	// EnsureAuth fails both refresh and re-login.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if a := c.Auth(); a == nil {
					t.Error("concurrent reader observed nil Auth()")
					return
				}
				_ = c.authenticatedPayload("default")
			}
		}
	}()

	err := c.EnsureAuth()
	close(stop)
	wg.Wait()

	if err == nil {
		t.Fatal("expected EnsureAuth to fail when cloud returns 500")
	}
	if c.Auth() == nil {
		t.Fatal("Auth() became nil after failed refresh+login")
	}
	if !c.NeedsRefresh() {
		t.Error("NeedsRefresh() should remain true after failed refresh+login")
	}
}

func TestDoAuthenticated_RetriesOn2001AndCoalesces(t *testing.T) {
	var refreshCalls, loginCalls, streamCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/user/refresh_token":
			refreshCalls.Add(1)
			time.Sleep(25 * time.Millisecond)
			// Simulate revoked refresh token so EnsureAuth falls back to Login.
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": "2001", "msg": "expired"})
		case "/api/user/login":
			loginCalls.Add(1)
			time.Sleep(25 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{
					"access_token":  "fresh_tok",
					"refresh_token": "fresh_ref",
					"user_id":       "uid-1",
				},
			})
		case "/new/v4/camera/get_streams":
			streamCalls.Add(1)
			if r.Header.Get("access_token") != "fresh_tok" || r.Header.Get("authorization") != "fresh_tok" {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": "2001", "msg": "token expired"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": []interface{}{
					map[string]interface{}{
						"params": map[string]interface{}{
							"signaling_url": "wss://wyze-mars-webcsrv.wyzecam.com?token=ok",
							"ice_servers":   []interface{}{},
						},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.AuthURL = srv.URL
	c.WyzeURL = srv.URL + "/app"
	c.NewWyzeURL = srv.URL + "/new"
	// Token looks locally valid (+10h) so EnsureAuth won't refresh proactively;
	// Wyze rejects it with code 2001 and forces reactive reauth + retry.
	c.SetAuth(&AuthState{
		AccessToken:  "revoked_tok",
		RefreshToken: "revoked_ref",
		PhoneID:      "ph-1",
		ExpiresAt:    time.Now().Add(10 * time.Hour),
	})

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cfg, err := c.GetCameraKVSConfig("AABBCCDDEEFF", "HL_CAM4")
			if err != nil {
				errs <- err
				return
			}
			if cfg.SignalingURL != "wss://wyze-mars-webcsrv.wyzecam.com?token=ok" {
				t.Errorf("SignalingURL = %q", cfg.SignalingURL)
			}
			errs <- nil
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("GetCameraKVSConfig failed: %v", err)
		}
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Errorf("refresh_token calls = %d, want 1", got)
	}
	if got := loginCalls.Load(); got != 1 {
		t.Errorf("login calls = %d, want 1", got)
	}
	if got := c.Auth().AccessToken; got != "fresh_tok" {
		t.Errorf("AccessToken = %q, want fresh_tok", got)
	}
	if got := streamCalls.Load(); got < workers {
		t.Errorf("expected at least %d get_streams calls, got %d", workers, got)
	}
}

func TestDoAuthenticated_Retries2001AtMostOnce(t *testing.T) {
	var apiCalls, refreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/user/refresh_token":
			refreshCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{
					"access_token":  "still_rejected_tok",
					"refresh_token": "ref2",
				},
			})
		case "/app/v2/home_page/get_object_list":
			apiCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": "2001", "msg": "still expired"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.WyzeURL = srv.URL + "/app"
	c.SetAuth(&AuthState{
		AccessToken:  "old_tok",
		RefreshToken: "ref1",
		PhoneID:      "ph-1",
		ExpiresAt:    time.Now().Add(10 * time.Hour),
	})

	_, err := c.GetCameraList()
	if err == nil {
		t.Fatal("expected error when 2001 persists after refresh")
	}
	if !isAccessTokenExpired(err) {
		t.Errorf("expected wrapped 2001 error, got %v", err)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Errorf("refresh_token calls = %d, want 1", got)
	}
	if got := apiCalls.Load(); got != 2 {
		t.Errorf("get_object_list calls = %d, want 2 (initial + 1 retry)", got)
	}
}

func TestEnsureAuth_CoalescesConcurrentInitialLogins(t *testing.T) {
	var loginCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/user/login" {
			loginCalls.Add(1)
			time.Sleep(30 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{
					"access_token":  "initial_tok",
					"refresh_token": "initial_ref",
					"user_id":       "uid-1",
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.AuthURL = srv.URL

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- c.EnsureAuth()
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("EnsureAuth failed: %v", err)
		}
	}
	if got := loginCalls.Load(); got != 1 {
		t.Errorf("login called %d times across %d cold-start callers, want 1", got, workers)
	}
	if got := c.Auth().AccessToken; got != "initial_tok" {
		t.Errorf("AccessToken = %q, want initial_tok", got)
	}
}

func TestDoAuthenticated_2001RecoversViaRefreshWithoutLogin(t *testing.T) {
	var refreshCalls, loginCalls, recoverCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/user/refresh_token":
			refreshCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{
					"access_token":  "refreshed_tok",
					"refresh_token": "refreshed_ref",
				},
			})
		case "/api/user/login":
			loginCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case "/app/v2/home_page/get_object_list":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["access_token"] != "refreshed_tok" {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": "2001", "msg": "expired"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{"device_list": []interface{}{}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.AuthURL = srv.URL
	c.WyzeURL = srv.URL + "/app"
	c.SetAuthObserver(
		func(err error) { t.Errorf("unexpected auth failure callback: %v", err) },
		func() { recoverCalls.Add(1) },
	)
	c.SetAuth(&AuthState{
		AccessToken:  "old_tok",
		RefreshToken: "valid_ref",
		PhoneID:      "ph-1",
		ExpiresAt:    time.Now().Add(10 * time.Hour),
	})

	cams, err := c.GetCameraList()
	if err != nil {
		t.Fatalf("GetCameraList: %v", err)
	}
	if len(cams) != 0 {
		t.Errorf("cams = %d, want 0", len(cams))
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Errorf("refresh_token calls = %d, want 1", got)
	}
	if got := loginCalls.Load(); got != 0 {
		t.Errorf("login calls = %d, want 0 when refresh succeeds", got)
	}
	if got := recoverCalls.Load(); got != 1 {
		t.Errorf("onAuthRecover calls = %d, want 1", got)
	}
}

func TestDoAuthenticated_2001FailureZeroesExpiresAtAndNotifiesObserver(t *testing.T) {
	var failureCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/v2/auto/run_action":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": "2001", "msg": "expired"})
		case "/app/user/refresh_token", "/api/user/login":
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": "1000", "msg": "down"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.AuthURL = srv.URL
	c.WyzeURL = srv.URL + "/app"
	c.SetAuthObserver(
		func(err error) { failureCalls.Add(1) },
		func() { t.Error("unexpected auth recover callback") },
	)
	c.SetAuth(&AuthState{
		AccessToken:  "revoked_tok",
		RefreshToken: "revoked_ref",
		PhoneID:      "ph-1",
		ExpiresAt:    time.Now().Add(10 * time.Hour),
	})

	err := c.RunAction(CameraInfo{MAC: "AABB", Model: "HL_CAM4"}, "restart")
	if err == nil {
		t.Fatal("expected RunAction to fail when reauth fails")
	}
	if c.Auth() == nil {
		t.Fatal("Auth() must remain non-nil after failed forced reauth")
	}
	if !c.NeedsRefresh() {
		t.Error("NeedsRefresh() should be true after forced 2001 reauth failed (ExpiresAt should be zeroed)")
	}
	if got := failureCalls.Load(); got != 1 {
		t.Errorf("onAuthFailure calls = %d, want 1", got)
	}
}

func TestDoAuthenticated_Non2001ErrorsDoNotReauthOrRetry(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   map[string]interface{}
	}{
		{"wyze_1000", http.StatusOK, map[string]interface{}{"code": "1000", "msg": "internal"}},
		{"http_429", http.StatusTooManyRequests, map[string]interface{}{"code": "0", "msg": "rate limited"}},
		{"http_500", http.StatusInternalServerError, map[string]interface{}{"code": "0", "msg": "server error"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var apiCalls, reauthCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/app/user/refresh_token", "/api/user/login":
					reauthCalls.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
				case "/app/user/get_user_info":
					apiCalls.Add(1)
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(tc.body)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
			c.AuthURL = srv.URL
			c.WyzeURL = srv.URL + "/app"
			c.SetAuth(&AuthState{
				AccessToken:  "valid_tok",
				RefreshToken: "valid_ref",
				PhoneID:      "ph-1",
				ExpiresAt:    time.Now().Add(10 * time.Hour),
			})

			if _, err := c.GetUserInfo(); err == nil {
				t.Fatal("expected error")
			}
			if got := apiCalls.Load(); got != 1 {
				t.Errorf("API called %d times, want 1 (no retry)", got)
			}
			if got := reauthCalls.Load(); got != 0 {
				t.Errorf("reauth called %d times, want 0", got)
			}
		})
	}
}

func TestAuth_CopyIsolation(t *testing.T) {
	c := NewClient(Credentials{}, "v", zerolog.Nop())
	orig := &AuthState{AccessToken: "tok1", RefreshToken: "ref1", PhoneID: "ph1"}
	c.SetAuth(orig)

	// Mutating caller's input struct must not alter stored state.
	orig.AccessToken = "mutated_input"
	got := c.Auth()
	if got.AccessToken != "tok1" {
		t.Fatalf("SetAuth did not clone input: got %q", got.AccessToken)
	}

	// Mutating returned snapshot must not alter stored state.
	got.AccessToken = "mutated_output"
	if again := c.Auth(); again.AccessToken != "tok1" {
		t.Fatalf("Auth() did not return a clone: got %q", again.AccessToken)
	}
}

func TestRefreshToken_EmptyAccessTokenFallsBackToLogin(t *testing.T) {
	var loginCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/user/refresh_token":
			// Wyze returns code=1 without an access_token.
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{},
			})
		case "/api/user/login":
			loginCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{
					"access_token":  "login_tok",
					"refresh_token": "login_ref",
					"user_id":       "uid-1",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.AuthURL = srv.URL
	c.WyzeURL = srv.URL + "/app"
	c.SetAuth(&AuthState{
		AccessToken:  "old_tok",
		RefreshToken: "old_ref",
		PhoneID:      "ph-1",
		ExpiresAt:    time.Now().Add(-1 * time.Minute),
	})

	if err := c.EnsureAuth(); err != nil {
		t.Fatalf("EnsureAuth: %v", err)
	}
	if got := loginCalls.Load(); got != 1 {
		t.Errorf("login calls = %d, want 1 fallback login", got)
	}
	if got := c.Auth().AccessToken; got != "login_tok" {
		t.Errorf("AccessToken = %q, want login_tok", got)
	}
}

func TestMarsRegisterGWUser_ConcurrentWithRefresh(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, marsRegisterPath):
			_ = json.NewEncoder(w).Encode(marsEnvelope{
				Code: 1,
				Msg:  "ok",
				Data: marsAccessCredential{
					AccessID:    "42",
					AccessToken: strings.Repeat("a", 128),
				},
			})
		case r.URL.Path == "/app/user/refresh_token":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{
					"access_token":  "refreshed_tok",
					"refresh_token": "refreshed_ref",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.WyzeURL = srv.URL + "/app"
	c.httpClient = &http.Client{
		Transport: rewriteHostTransport{target: srv.URL, next: http.DefaultTransport},
	}
	c.SetAuth(&AuthState{
		AccessToken:  "tok_v1",
		RefreshToken: "ref_v1",
		PhoneID:      "ph-1",
		ExpiresAt:    time.Now().Add(1 * time.Hour),
	})

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _, err := c.MarsRegisterGWUser(context.Background(), "AABBCCDDEEFF")
			errs <- err
		}()
		go func() {
			defer wg.Done()
			_, err := c.RefreshToken()
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Mars/Refresh failed: %v", err)
		}
	}
}
