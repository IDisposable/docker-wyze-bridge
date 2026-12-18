package wyzeapi

import (
	"bytes"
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

func cameraListResponse(ip string) map[string]interface{} {
	return map[string]interface{}{
		"code": "1",
		"data": map[string]interface{}{
			"device_list": []interface{}{
				map[string]interface{}{
					"product_type":  "Camera",
					"product_model": "HL_CAM4",
					"mac":           "AABBCCDDEEFF",
					"nickname":      "Front Door",
					"enr":           "secret_enr",
					"device_params": map[string]interface{}{
						"p2p_id": "UIDFRONTDOOR12345678",
						"ip":     ip,
					},
				},
			},
		},
	}
}

func TestEnsureAuth_EmptyRefreshTokenResponseLogsIn(t *testing.T) {
	var loginCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/user/login":
			loginCalls.Add(1)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{"access_token": "login_tok", "refresh_token": "login_ref"},
			})
		case "/app/user/refresh_token":
			json.NewEncoder(w).Encode(map[string]interface{}{"code": "1", "data": map[string]interface{}{}})
		}
	}))
	defer srv.Close()

	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.AuthURL = srv.URL
	c.WyzeURL = srv.URL + "/app"
	c.SetAuth(&AuthState{AccessToken: "old", RefreshToken: "ref", PhoneID: "ph", ExpiresAt: time.Now().Add(-time.Hour)})

	if err := c.EnsureAuth(); err != nil {
		t.Fatalf("EnsureAuth: %v", err)
	}
	if loginCalls.Load() != 1 {
		t.Errorf("login calls = %d, want 1", loginCalls.Load())
	}
	if a := c.Auth(); a.AccessToken != "login_tok" || a.PhoneID != "ph" {
		t.Errorf("auth = %+v, want login_tok with phone id ph", a)
	}
}

func TestAuth_ReadersRaceWriters(t *testing.T) {
	// Run with -race: readers and writers of the auth state must not
	// race, and a snapshot must not change after it is taken.
	c := NewClient(Credentials{}, "v", zerolog.Nop())
	c.SetAuth(&AuthState{AccessToken: "a", PhoneID: "ph", ExpiresAt: time.Now().Add(time.Hour)})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 500 {
			c.SetAuth(&AuthState{AccessToken: strings.Repeat("t", i%7+1), PhoneID: "ph", ExpiresAt: time.Now().Add(time.Hour)})
		}
	}()
	go func() {
		defer wg.Done()
		for range 500 {
			a := c.Auth()
			tok := a.AccessToken
			_ = c.NeedsRefresh()
			if p := authenticatedPayload(a, "default"); p["access_token"] != tok {
				t.Errorf("snapshot changed: %v != %q", p["access_token"], tok)
				return
			}
		}
	}()
	wg.Wait()
}

func TestGetCameraList_ConcurrentCallersShareOneRelogin(t *testing.T) {
	var loginCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/user/login":
			loginCalls.Add(1)
			time.Sleep(20 * time.Millisecond)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{"access_token": "fresh", "refresh_token": "ref"},
			})
		case "/v2/home_page/get_object_list":
			var body map[string]interface{}
			json.NewDecoder(r.Body).Decode(&body)
			if body["access_token"] != "fresh" {
				json.NewEncoder(w).Encode(map[string]interface{}{"code": "2001", "msg": "access token expired"})
				return
			}
			json.NewEncoder(w).Encode(cameraListResponse("192.168.1.100"))
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"}, "v", zerolog.Nop())
	c.AuthURL = srv.URL
	c.WyzeURL = srv.URL
	c.SetAuth(&AuthState{AccessToken: "stale", PhoneID: "ph", ExpiresAt: time.Now().Add(2 * time.Hour)})

	const callers = 16
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.GetCameraList(); err != nil {
				errs <- err
			}
			_ = c.Auth()
			_ = c.NeedsRefresh()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("GetCameraList: %v", err)
	}
	if loginCalls.Load() != 1 {
		t.Errorf("login calls = %d, want 1", loginCalls.Load())
	}
}

func TestGetCameraList_MissingP2PWarnsOnce(t *testing.T) {
	var ip atomic.Value
	ip.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(cameraListResponse(ip.Load().(string)))
	}))
	defer srv.Close()

	var logs bytes.Buffer
	c := NewClient(Credentials{}, "v", zerolog.New(&logs).Level(zerolog.DebugLevel))
	c.WyzeURL = srv.URL
	c.SetAuth(&AuthState{AccessToken: "tok", PhoneID: "ph", ExpiresAt: time.Now().Add(2 * time.Hour)})

	warns := func() int {
		n := 0
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, `"level":"warn"`) && strings.Contains(line, "missing P2P params") {
				n++
			}
		}
		return n
	}
	list := func() {
		t.Helper()
		if _, err := c.GetCameraList(); err != nil {
			t.Fatalf("GetCameraList: %v", err)
		}
	}

	list()
	list()
	if got := warns(); got != 1 {
		t.Fatalf("warns after two missing discoveries = %d, want 1", got)
	}
	ip.Store("192.168.1.100")
	list()
	ip.Store("")
	list()
	if got := warns(); got != 2 {
		t.Errorf("warns after the device came back and went missing again = %d, want 2", got)
	}
}
