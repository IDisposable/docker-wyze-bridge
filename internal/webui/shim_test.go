package webui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/shimkey"
	"github.com/IDisposable/docker-wyze-bridge/internal/lanresolve"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// newShimReq builds a loopback request — the shim's requireLoopback
// middleware rejects anything else, so every test that exercises a
// handler directly needs this remote addr.
func newShimReq(method, target string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "127.0.0.1:54321"
	return req
}

// injectGwellCam adds a GW_WC (Window Cam) — the sole LAN-direct
// Gwell-P2P model in the default registry — to the manager. That's
// the shape gwell-proxy's CameraList speaks: IsGwell && !IsWebRTC.
func injectGwellCam(srv *Server, mac, name, lanIP string) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{
		Name:  name,
		Model: "GW_WC",
		MAC:   mac,
		LanIP: lanIP,
	}, "hd", true, false)
	srv.camMgr.InjectCamera(name, cam)
}

func TestShim_CameraList_EmptyWhenNoGwell(t *testing.T) {
	srv, _ := testServer(t)
	// Inject a TUTK camera — should NOT appear in the list.
	cam := camera.NewCamera(wyzeapi.CameraInfo{
		Name: "front_door", Model: "HL_CAM4", MAC: "AABBCC112233",
	}, "hd", true, false)
	srv.camMgr.InjectCamera("front_door", cam)

	w := httptest.NewRecorder()
	srv.handleShimCameraList(w, newShimReq("GET", "/internal/wyze/Camera/CameraList"))

	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	var got []string
	_ = json.NewDecoder(w.Body).Decode(&got)
	if len(got) != 0 {
		t.Errorf("expected empty list, got %v", got)
	}
}

func TestShim_CameraList_ExcludesWebRTCStreamers(t *testing.T) {
	// gwell-proxy's CameraList must NOT contain doorbell-lineage
	// cameras that are routed to go2rtc's WebRTC handler — otherwise
	// both proxies fight over the same camera and the WebRTC-lineage
	// ones land in a permanent Gwell P2P retry loop.
	srv, _ := testServer(t)
	webrtcByModel := camera.NewCamera(wyzeapi.CameraInfo{
		Name: "front_door", Model: "AN_RDB1", MAC: "AABBCC001122", LanIP: "",
	}, "hd", true, false)
	srv.camMgr.InjectCamera("front_door", webrtcByModel)

	w := httptest.NewRecorder()
	srv.handleShimCameraList(w, newShimReq("GET", "/internal/wyze/Camera/CameraList"))

	var got []string
	_ = json.NewDecoder(w.Body).Decode(&got)
	if len(got) != 0 {
		t.Errorf("expected empty list (WebRTC-routed doorbell), got %v", got)
	}
}

func TestShim_CameraList_IncludesOG(t *testing.T) {
	// OG (GW_GC1) streams over gwell-proxy, even with no LAN IP from
	// the cloud.
	srv, _ := testServer(t)
	og := camera.NewCamera(wyzeapi.CameraInfo{
		Name: "og_cam", Model: "GW_GC1", MAC: "DDEEFF001122", LanIP: "",
	}, "hd", true, false)
	srv.camMgr.InjectCamera("og_cam", og)

	w := httptest.NewRecorder()
	srv.handleShimCameraList(w, newShimReq("GET", "/internal/wyze/Camera/CameraList"))

	var got []string
	_ = json.NewDecoder(w.Body).Decode(&got)
	if len(got) != 1 || got[0] != "DDEEFF001122" {
		t.Errorf("CameraList = %v, want [DDEEFF001122]", got)
	}
}

func TestShim_CameraList_OnlyGwell(t *testing.T) {
	srv, _ := testServer(t)
	injectGwellCam(srv, "BEBEBEBEBEBE", "doorbell_pro", "10.0.0.5")
	// Add a TUTK camera — shouldn't appear.
	tutk := camera.NewCamera(wyzeapi.CameraInfo{
		Name: "tutk_cam", Model: "HL_CAM4", MAC: "112233445566",
	}, "hd", true, false)
	srv.camMgr.InjectCamera("tutk_cam", tutk)

	w := httptest.NewRecorder()
	srv.handleShimCameraList(w, newShimReq("GET", "/internal/wyze/Camera/CameraList"))

	var got []string
	_ = json.NewDecoder(w.Body).Decode(&got)
	if len(got) != 1 || got[0] != "BEBEBEBEBEBE" {
		t.Errorf("want [BEBEBEBEBEBE], got %v", got)
	}
}

func TestShim_DeviceInfo_Found(t *testing.T) {
	srv, _ := testServer(t)
	injectGwellCam(srv, "BEBEBEBEBEBE", "doorbell_pro", "10.0.0.5")

	w := httptest.NewRecorder()
	srv.handleShimDeviceInfo(w, newShimReq("GET", "/internal/wyze/Camera/DeviceInfo?deviceId=BEBEBEBEBEBE"))

	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var got map[string]string
	_ = json.NewDecoder(w.Body).Decode(&got)
	if got["cameraId"] != "BEBEBEBEBEBE" || got["streamName"] != "doorbell_pro" || got["lanIp"] != "10.0.0.5" {
		t.Errorf("unexpected payload: %v", got)
	}
}

type shimResolver struct {
	ip    string
	calls int
}

func (r *shimResolver) Resolve(context.Context, lanresolve.Target) lanresolve.Result {
	r.calls++
	return lanresolve.Result{IP: r.ip, Verified: r.ip != "", Source: "neigh"}
}

func (r *shimResolver) Check(context.Context, string, string) (bool, error) { return true, nil }

func TestShim_DeviceInfo_ResolvesEmptyLanIP(t *testing.T) {
	srv, _ := testServer(t)
	res := &shimResolver{ip: "192.168.1.247"}
	srv.camMgr.SetLANResolver(res)
	injectGwellCam(srv, "BEBEBEBEBEBE", "og_cam", "")

	w := httptest.NewRecorder()
	srv.handleShimDeviceInfo(w, newShimReq("GET", "/internal/wyze/Camera/DeviceInfo?deviceId=BEBEBEBEBEBE"))

	var got map[string]string
	_ = json.NewDecoder(w.Body).Decode(&got)
	if got["lanIp"] != "192.168.1.247" {
		t.Errorf("lanIp = %q, want 192.168.1.247", got["lanIp"])
	}

	w = httptest.NewRecorder()
	srv.handleShimDeviceInfo(w, newShimReq("GET", "/internal/wyze/Camera/DeviceInfo?deviceId=BEBEBEBEBEBE"))
	if res.calls != 1 {
		t.Errorf("resolver calls = %d, want 1 (known address is not resolved again)", res.calls)
	}
}

func TestShim_DeviceInfo_CaseInsensitive(t *testing.T) {
	srv, _ := testServer(t)
	injectGwellCam(srv, "BEBEBEBEBEBE", "doorbell_pro", "")

	w := httptest.NewRecorder()
	// lower-case MAC in the query string — should still resolve.
	srv.handleShimDeviceInfo(w, newShimReq("GET", "/internal/wyze/Camera/DeviceInfo?deviceId=bebebebebebe"))
	if w.Code != http.StatusOK {
		t.Errorf("expected case-insensitive lookup to succeed, got %d", w.Code)
	}
}

func TestShim_DeviceInfo_NotFound(t *testing.T) {
	srv, _ := testServer(t)
	w := httptest.NewRecorder()
	srv.handleShimDeviceInfo(w, newShimReq("GET", "/internal/wyze/Camera/DeviceInfo?deviceId=DEADBEEFDEAD"))
	if w.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404", w.Code)
	}
}

func TestShim_CameraToken_NoMinter(t *testing.T) {
	srv, _ := testServer(t)
	injectGwellCam(srv, "BEBEBEBEBEBE", "doorbell_pro", "")

	w := httptest.NewRecorder()
	srv.handleShimCameraToken(w, newShimReq("GET", "/internal/wyze/Camera/CameraToken?deviceId=BEBEBEBEBEBE"))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status %d, want 503 when Mars not wired", w.Code)
	}
}

// fakeMarsMinter lets us exercise the wired path without pulling in
// internal/wyzeapi's real Mars implementation (which doesn't exist yet).
type fakeMarsMinter struct {
	id, token string
	err       error
}

func (f *fakeMarsMinter) MarsRegisterGWUser(ctx context.Context, deviceID string) (string, string, error) {
	return f.id, f.token, f.err
}

func TestShim_CameraToken_Success(t *testing.T) {
	srv, _ := testServer(t)
	injectGwellCam(srv, "BEBEBEBEBEBE", "doorbell_pro", "")
	srv.SetMarsMinter(&fakeMarsMinter{id: "12345", token: "abcdef"})

	w := httptest.NewRecorder()
	srv.handleShimCameraToken(w, newShimReq("GET", "/internal/wyze/Camera/CameraToken?deviceId=BEBEBEBEBEBE"))

	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var got map[string]string
	_ = json.NewDecoder(w.Body).Decode(&got)
	if got["accessId"] != "12345" || got["accessToken"] != "abcdef" {
		t.Errorf("payload = %v", got)
	}
}

func TestShim_CameraToken_MarsError(t *testing.T) {
	srv, _ := testServer(t)
	injectGwellCam(srv, "BEBEBEBEBEBE", "doorbell_pro", "")
	srv.SetMarsMinter(&fakeMarsMinter{err: errors.New("upstream 500")})

	w := httptest.NewRecorder()
	srv.handleShimCameraToken(w, newShimReq("GET", "/internal/wyze/Camera/CameraToken?deviceId=BEBEBEBEBEBE"))
	if w.Code != http.StatusBadGateway {
		t.Errorf("status %d, want 502 when Mars returns error", w.Code)
	}
}

func TestShim_RequireLoopback_RejectsNonLoopback(t *testing.T) {
	srv, _ := testServer(t)
	injectGwellCam(srv, "BEBEBEBEBEBE", "doorbell_pro", "")

	wrapped := requireLoopback(srv.handleShimCameraList)

	// From a LAN address — middleware should 404, not invoke the handler.
	req := httptest.NewRequest("GET", "/internal/wyze/Camera/CameraList", nil)
	req.RemoteAddr = "192.168.1.50:12345"
	w := httptest.NewRecorder()
	wrapped(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("LAN caller got %d, want 404 (loopback-only)", w.Code)
	}
}

// A reverse proxy on this host connects from loopback too.
func TestShim_RequireLoopback_RejectsProxies(t *testing.T) {
	h := requireLoopback(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, tc := range []struct {
		name, remote, host, header string
		want                       int
	}{
		{"go2rtc", "127.0.0.1:5", "127.0.0.1:5080", "", http.StatusOK},
		{"IPv6", "[::1]:5", "[::1]:5080", "", http.StatusOK},
		{"localhost", "127.0.0.1:5", "localhost", "", http.StatusOK},
		{"proxy that keeps the host", "127.0.0.1:5", "cams.example.com", "", http.StatusNotFound},
		{"proxy with a header", "127.0.0.1:5", "127.0.0.1:5080", "X-Forwarded-For", http.StatusNotFound},
		{"LAN address as host", "127.0.0.1:5", "192.168.1.2:5080", "", http.StatusNotFound},
		{"LAN client", "192.168.1.5:5", "127.0.0.1:5080", "", http.StatusNotFound},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr, req.Host = tc.remote, tc.host
		if tc.header != "" {
			req.Header.Set(tc.header, "203.0.113.9")
		}
		w := httptest.NewRecorder()
		h(w, req)
		if w.Code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.want)
		}
	}
}

// Every route of gwell-proxy needs the key, also from loopback.
func TestShim_NeedsKey(t *testing.T) {
	srv, _ := testServer(t)
	mux := http.NewServeMux()
	srv.registerRoutes(mux)
	if srv.ShimKey() == "" {
		t.Fatal("no key")
	}
	get := func(path, key string) int {
		req := newShimReq("GET", path)
		req.Host = "127.0.0.1:5080"
		if key != "" {
			req.Header.Set(shimkey.Header, key)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code
	}
	for _, route := range []string{"CameraList", "DeviceInfo", "CameraToken"} {
		path := "/internal/wyze/Camera/" + route
		for _, key := range []string{"", "wrong"} {
			if got := get(path, key); got != http.StatusForbidden {
				t.Errorf("%s with key %q: %d, want 403", route, key, got)
			}
		}
		if got := get(path, srv.ShimKey()); got == http.StatusForbidden || got == http.StatusNotFound {
			t.Errorf("%s with the key: %d", route, got)
		}
	}
}

func TestShim_ErrorsAreJSON(t *testing.T) {
	srv, _ := testServer(t)
	for _, tc := range []struct {
		path   string
		status int
		h      http.HandlerFunc
	}{
		{"/internal/wyze/Camera/DeviceInfo", http.StatusBadRequest, srv.handleShimDeviceInfo},
		{"/internal/wyze/Camera/DeviceInfo?deviceId=AABBCCDDEEFF", http.StatusNotFound, srv.handleShimDeviceInfo},
	} {
		w := httptest.NewRecorder()
		tc.h(w, newShimReq("GET", tc.path))
		if w.Code != tc.status {
			t.Errorf("%s: status %d, want %d", tc.path, w.Code, tc.status)
		}
		var got map[string]string
		if err := json.NewDecoder(w.Body).Decode(&got); err != nil || got["error"] == "" {
			t.Errorf("%s: body not a JSON error: %v %v", tc.path, got, err)
		}
	}
}

func TestShim_CameraToken_GwellSettingsCamera(t *testing.T) {
	// A Cam Pan Duo on WebRTC still takes Gwell settings, so
	// gwell-proxy can mint its token. It stays off the stream list.
	duo := wyzeapi.ModelSpecFor("GW_DUO")
	t.Cleanup(func() { wyzeapi.RegisterModel("GW_DUO", duo) })
	wyzeapi.ApplyModelOverrides("GW_DUO:is_webrtc=true")
	srv, _ := testServer(t)
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "duo", Model: "GW_DUO", MAC: "AABBCCDDEE02"}, "hd", true, false)
	srv.camMgr.InjectCamera("duo", cam)
	srv.SetMarsMinter(&fakeMarsMinter{id: "1", token: "t"})

	w := httptest.NewRecorder()
	srv.handleShimCameraToken(w, newShimReq("GET", "/internal/wyze/Camera/CameraToken?deviceId=AABBCCDDEE02"))
	if w.Code != http.StatusOK {
		t.Fatalf("token status %d: %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	srv.handleShimCameraList(w, newShimReq("GET", "/internal/wyze/Camera/CameraList"))
	if strings.Contains(w.Body.String(), "AABBCCDDEE02") {
		t.Errorf("Duo in the stream list: %s", w.Body.String())
	}
}
