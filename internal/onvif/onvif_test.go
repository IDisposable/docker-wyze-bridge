package onvif

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

type fakePTZ struct {
	mu    sync.Mutex
	calls []string
	pos   wyzectl.PTZPosition
	swap  wyzectl.Swap
	// posErr is the error of GetPTZPosition.
	posErr error
	// rotate replaces the reply of RotateByAction.
	rotate func(dir wyzectl.RotationDirection) error
}

func (f *fakePTZ) PTZSwap(context.Context, string) wyzectl.Swap { return f.swap }

func (f *fakePTZ) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakePTZ) record(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakePTZ) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return ""
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakePTZ) RotateByAction(_ context.Context, cam string, dir wyzectl.RotationDirection, speed uint8) error {
	f.record(fmt.Sprintf("rotate %s %d %d", cam, dir, speed))
	if f.rotate != nil {
		return f.rotate(dir)
	}
	return nil
}

func (f *fakePTZ) SetPTZPosition(_ context.Context, cam string, v uint8, h uint16) error {
	f.record(fmt.Sprintf("goto %s %d %d", cam, v, h))
	return nil
}

func (f *fakePTZ) GetPTZPosition(_ context.Context, cam string) (wyzectl.PTZPosition, error) {
	return f.pos, f.posErr
}

func (f *fakePTZ) Step(_ context.Context, cam string, dir wyzectl.RotationDirection, deg int) error {
	f.record(fmt.Sprintf("step %s %d %d", cam, dir, deg))
	return nil
}

func (f *fakePTZ) ResetRotation(_ context.Context, cam string) error {
	f.record("home " + cam)
	return nil
}

// freePort returns a port the OS considers free right now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func newTestServer(t *testing.T, cams []Camera, user, pass string, mods ...func(*Config)) *Server {
	t.Helper()
	cfg := Config{
		Port:     freePort(t),
		Username: user,
		Password: pass,
		HostIP:   "home.example.com", // a public name; clients must not get it
		RTSPPort: 8554,
		SnapshotURI: func(host, stream string) string {
			return "http://" + host + ":1984/api/frame.jpeg?src=" + stream
		},
		Cameras: func() []Camera { return cams },
		Version: "test",
	}
	for _, mod := range mods {
		mod(&cfg)
	}
	s := New(cfg, zerolog.Nop())
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	s.Sync()
	t.Cleanup(s.stopAll)
	return s
}

func TestStreamURICarriesRTSPUser(t *testing.T) {
	s := newTestServer(t, testCams, "viewer", "p@ss", func(c *Config) {
		c.RTSPUser, c.RTSPPass = "viewer", "p@ss"
	})
	_, body := post(t, devURL(t, s, "front_door"), soapReq(nsMedia, `<x:GetStreamUri><x:ProfileToken>main</x:ProfileToken></x:GetStreamUri>`, usernameToken("viewer", "p@ss")))
	if !strings.Contains(body, "rtsp://viewer:p%40ss@127.0.0.1:8554/front_door") {
		t.Errorf("stream URI: %s", body)
	}
}

// devURL is the device service URL of a camera on 127.0.0.1.
func devURL(t *testing.T, s *Server, name string) string {
	t.Helper()
	ep, ok := s.Devices()[name]
	if !ok {
		t.Fatalf("no device for %s: %v", name, s.Devices())
	}
	return "http://127.0.0.1:" + ep
}

func soapReq(ns, body, header string) string {
	return `<?xml version="1.0"?><s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:x="` + ns + `">` +
		`<s:Header>` + header + `</s:Header><s:Body>` + body + `</s:Body></s:Envelope>`
}

func post(t *testing.T, target, payload string) (int, string) {
	t.Helper()
	resp, err := http.Post(target, "application/soap+xml", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if _, err := parseXML(b); err != nil {
		t.Fatalf("response is not well-formed XML: %v\n%s", err, b)
	}
	return resp.StatusCode, string(b)
}

func usernameToken(user, pass string) string {
	return usernameTokenAt(user, pass, []byte("0123456789abcdef"), time.Now())
}

func usernameTokenAt(user, pass string, nonce []byte, createdAt time.Time) string {
	created := createdAt.UTC().Format(time.RFC3339Nano)
	h := sha1.New()
	h.Write(nonce)
	h.Write([]byte(created))
	h.Write([]byte(pass))
	digest := base64.StdEncoding.EncodeToString(h.Sum(nil))
	return `<wsse:Security xmlns:wsse="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd"` +
		` xmlns:wsu="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">` +
		`<wsse:UsernameToken><wsse:Username>` + user + `</wsse:Username>` +
		`<wsse:Password Type="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest">` +
		digest + `</wsse:Password>` +
		`<wsse:Nonce>` + base64.StdEncoding.EncodeToString(nonce) + `</wsse:Nonce>` +
		`<wsu:Created>` + created + `</wsu:Created></wsse:UsernameToken></wsse:Security>`
}

var testCams = []Camera{
	{Name: "front_door", Nickname: "Front Door", Model: "WYZE_CAKP2JFUS", ModelName: "V3", MAC: "AABBCCDDEE01", Firmware: "4.36.1"},
	{Name: "garage", Nickname: "Garage", Model: "HL_PAN3", ModelName: "Pan V3", MAC: "AABBCCDDEE02", PTZ: true},
}

func TestOneDevicePerCamera(t *testing.T) {
	s := newTestServer(t, testCams, "", "")
	devs := s.Devices()
	port := strconv.Itoa(s.cfg.Port)
	if devs["front_door"] != port+"/onvif/front_door/device_service" || devs["garage"] != port+"/onvif/garage/device_service" {
		t.Fatalf("want both cameras on the shared port by name, got %v", devs)
	}
	for name := range devs {
		_, body := post(t, devURL(t, s, name), soapReq(nsDevice, `<x:GetDeviceInformation/>`, ""))
		if !strings.Contains(body, "<tds:Manufacturer>Wyze</tds:Manufacturer>") {
			t.Errorf("%s: no manufacturer in %s", name, body)
		}
	}
	// Each device's own XAddrs carry its path.
	_, body := post(t, devURL(t, s, "garage"), soapReq(nsDevice, `<x:GetCapabilities/>`, ""))
	if !strings.Contains(body, "http://127.0.0.1:"+port+"/onvif/garage/media_service") ||
		!strings.Contains(body, "http://127.0.0.1:"+port+"/onvif/garage/ptz_service") {
		t.Errorf("capabilities XAddrs: %s", body)
	}
	_, body = post(t, devURL(t, s, "front_door"), soapReq(nsMedia, `<x:GetStreamUri><x:ProfileToken>main</x:ProfileToken></x:GetStreamUri>`, ""))
	if !strings.Contains(body, "rtsp://127.0.0.1:8554/front_door") {
		t.Errorf("stream URI: %s", body)
	}
	_, body = post(t, devURL(t, s, "garage"), soapReq(nsMedia2, `<x:GetSnapshotUri><x:ProfileToken>main</x:ProfileToken></x:GetSnapshotUri>`, ""))
	if !strings.Contains(body, "http://127.0.0.1:1984/api/frame.jpeg?src=garage") {
		t.Errorf("snapshot URI: %s", body)
	}
	// Any service path works, the MAC works in place of the name, and
	// the path with no camera is not a device.
	base := "http://127.0.0.1:" + port + "/onvif/"
	if _, body := post(t, base+"AA:BB:CC:DD:EE:02/media_service", soapReq(nsMedia, `<x:GetProfiles/>`, "")); !strings.Contains(body, "ptzc0") {
		t.Errorf("by MAC: %s", body)
	}
	for _, path := range []string{"device_service", "nobody/device_service"} {
		resp, err := http.Post(base+path, "application/soap+xml", strings.NewReader(soapReq(nsDevice, `<x:GetDeviceInformation/>`, "")))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: got %d", path, resp.StatusCode)
		}
	}
}

// A substream is a device of its own, so a client that takes any profile of
// a device can only get that stream.
func TestSubstreamDevice(t *testing.T) {
	sub := testCams[1]
	sub.Name, sub.PTZName, sub.MAC, sub.Width = "garage_sub", "garage", SubMAC(sub.MAC), 854
	own := freePort(t)
	s := newTestServer(t, []Camera{testCams[1], sub}, "", "", func(c *Config) {
		c.OwnPort = func(name string) (int, bool) { return own, name == "garage_sub" }
	})
	ptz := &fakePTZ{}
	s.SetPTZ(ptz)

	devs := s.Devices()
	if len(devs) != 2 || devs["garage_sub"] != strconv.Itoa(own)+"/onvif/device_service" {
		t.Fatalf("devices %v", devs)
	}
	dev := devURL(t, s, "garage_sub")
	_, body := post(t, dev, soapReq(nsMedia, `<x:GetProfiles/>`, ""))
	if strings.Count(body, "<trt:Profiles ") != 1 || !strings.Contains(body, "<tt:Width>854</tt:Width><tt:Height>480</tt:Height>") {
		t.Errorf("profiles: %s", body)
	}
	_, body = post(t, dev, soapReq(nsMedia, `<x:GetStreamUri><x:ProfileToken>main</x:ProfileToken></x:GetStreamUri>`, ""))
	if !strings.Contains(body, "rtsp://127.0.0.1:8554/garage_sub<") {
		t.Errorf("stream URI: %s", body)
	}
	post(t, dev, soapReq(nsPTZ, `<x:GotoHomePosition><x:ProfileToken>main</x:ProfileToken></x:GotoHomePosition>`, ""))
	if ptz.last() != "home garage" {
		t.Errorf("pan/tilt went to %q", ptz.last())
	}
	// The identity is not that of the main device.
	info := soapReq(nsDevice, `<x:GetDeviceInformation/>`, "")
	_, mainInfo := post(t, devURL(t, s, "garage"), info)
	_, subInfo := post(t, dev, info)
	if !strings.Contains(mainInfo, "<tds:SerialNumber>AABBCCDDEE02<") || !strings.Contains(subInfo, "<tds:SerialNumber>A8BBCCDDEE02<") {
		t.Errorf("serial numbers:\n%s\n%s", mainInfo, subInfo)
	}
}

func TestEveryOperationIsWellFormed(t *testing.T) {
	s := newTestServer(t, testCams, "", "")
	port := devURL(t, s, "garage")
	s.SetPTZ(&fakePTZ{})
	ops := map[string][]string{
		nsDevice: {"GetSystemDateAndTime", "GetCapabilities", "GetServices", "GetServiceCapabilities",
			"GetDeviceInformation", "GetHostname", "GetScopes", "GetNetworkInterfaces", "GetNetworkProtocols",
			"GetDNS", "GetNTP", "GetNetworkDefaultGateway", "GetDiscoveryMode", "GetUsers", "GetWsdlUrl",
			"SetSystemDateAndTime"},
		nsMedia: {"GetServiceCapabilities", "GetProfiles", "GetProfile", "GetVideoSources",
			"GetVideoSourceConfigurations", "GetVideoSourceConfiguration", "GetVideoEncoderConfigurations",
			"GetVideoEncoderConfiguration", "GetVideoEncoderConfigurationOptions", "GetStreamUri",
			"GetSnapshotUri", "GetAudioSources", "GetAudioEncoderConfigurationOptions", "GetGuaranteedNumberOfVideoEncoderInstances"},
		nsIO: {"GetServiceCapabilities", "GetVideoSources", "GetAudioSources", "GetAudioOutputs", "GetRelayOutputs"},
		nsMedia2: {"GetServiceCapabilities", "GetProfiles", "GetVideoSourceConfigurations",
			"GetVideoEncoderConfigurations", "GetVideoEncoderConfigurationOptions", "GetStreamUri", "GetSnapshotUri"},
		nsPTZ: {"GetServiceCapabilities", "GetNodes", "GetNode", "GetConfigurations", "GetConfiguration",
			"GetConfigurationOptions", "GetPresets", "GetStatus", "Stop", "GotoHomePosition"},
	}
	for ns, list := range ops {
		for _, op := range list {
			status, body := post(t, port, soapReq(ns, `<x:`+op+`/>`, ""))
			if status != http.StatusOK {
				t.Errorf("%s %s: status %d: %s", ns, op, status, body)
			}
		}
	}
	_, body := post(t, port, soapReq(nsDevice, `<x:GetServices><x:IncludeCapability>true</x:IncludeCapability></x:GetServices>`, ""))
	if !strings.Contains(body, nsPTZ) || !strings.Contains(body, `<tptz:Capabilities`) {
		t.Errorf("GetServices: no PTZ service with capabilities: %s", body)
	}
}

func TestUnknownOperationFaults(t *testing.T) {
	s := newTestServer(t, testCams, "", "")
	status, body := post(t, devURL(t, s, "front_door"), soapReq(nsDevice, `<x:CreateUsers/>`, ""))
	if status != http.StatusInternalServerError || !strings.Contains(body, "ter:ActionNotSupported") {
		t.Errorf("got %d %s", status, body)
	}
	// No PTZ service on a fixed camera.
	status, _ = post(t, devURL(t, s, "front_door"), soapReq(nsPTZ, `<x:GetNodes/>`, ""))
	if status != http.StatusInternalServerError {
		t.Errorf("PTZ on a fixed camera: got %d", status)
	}
}

func TestAuth(t *testing.T) {
	s := newTestServer(t, testCams[:1], "viewer", "secret")
	port := devURL(t, s, "front_door")

	if status, _ := post(t, port, soapReq(nsDevice, `<x:GetSystemDateAndTime/>`, "")); status != http.StatusOK {
		t.Errorf("pre-auth op: got %d", status)
	}
	if status, body := post(t, port, soapReq(nsMedia, `<x:GetProfiles/>`, "")); status != http.StatusUnauthorized ||
		!strings.Contains(body, "ter:NotAuthorized") {
		t.Errorf("no credentials: got %d %s", status, body)
	}
	digest := usernameToken("viewer", "secret")
	if status, _ := post(t, port, soapReq(nsMedia, `<x:GetProfiles/>`, digest)); status != http.StatusOK {
		t.Errorf("good digest: got %d", status)
	}
	if status, _ := post(t, port, soapReq(nsMedia, `<x:GetProfiles/>`, digest)); status != http.StatusUnauthorized {
		t.Errorf("replayed digest: got %d", status)
	}
	if status, _ := post(t, port, soapReq(nsMedia, `<x:GetProfiles/>`,
		usernameTokenAt("viewer", "secret", []byte("0123456789abcdef"), time.Now().Add(time.Second)))); status != http.StatusUnauthorized {
		t.Errorf("reused nonce with a new timestamp: got %d", status)
	}
	if status, _ := post(t, port, soapReq(nsMedia, `<x:GetProfiles/>`, usernameToken("viewer", "wrong"))); status != http.StatusUnauthorized {
		t.Errorf("bad digest: got %d", status)
	}

	req, _ := http.NewRequest(http.MethodPost, port,
		strings.NewReader(soapReq(nsMedia, `<x:GetProfiles/>`, "")))
	req.SetBasicAuth("viewer", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("basic auth: got %d", resp.StatusCode)
	}
}

func TestNonceCacheConcurrentUse(t *testing.T) {
	var cache nonceCache
	now := time.Now()
	results := make(chan bool, 32)
	var wg sync.WaitGroup
	for range cap(results) {
		wg.Go(func() {
			results <- cache.use([]byte("0123456789abcdef"), now.Add(time.Minute), now)
		})
	}
	wg.Wait()
	close(results)

	accepted := 0
	for ok := range results {
		if ok {
			accepted++
		}
	}
	if accepted != 1 {
		t.Errorf("accepted nonce %d times, want exactly once", accepted)
	}
}

func TestUsernameTokenTimestampAndNonceValidation(t *testing.T) {
	s := newTestServer(t, testCams[:1], "viewer", "secret")
	port := devURL(t, s, "front_door")

	tests := []struct {
		name  string
		nonce []byte
		at    time.Time
	}{
		{"stale", []byte("stale-nonce-12345"), time.Now().Add(-usernameTokenClockSkew - time.Minute)},
		{"future", []byte("future-nonce-1234"), time.Now().Add(usernameTokenClockSkew + time.Minute)},
		{"short nonce", []byte("short"), time.Now()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, _ := post(t, port, soapReq(nsMedia, `<x:GetProfiles/>`,
				usernameTokenAt("viewer", "secret", tt.nonce, tt.at)))
			if status != http.StatusUnauthorized {
				t.Errorf("got %d, want unauthorized", status)
			}
		})
	}
}

func TestPTZ(t *testing.T) {
	s := newTestServer(t, testCams, "", "")
	port := devURL(t, s, "garage")
	ptz := &fakePTZ{pos: wyzectl.PTZPosition{Vertical: 90, Horizontal: 180}}

	status, body := post(t, port, soapReq(nsPTZ, `<x:ContinuousMove><x:ProfileToken>main</x:ProfileToken></x:ContinuousMove>`, ""))
	if status == http.StatusOK || !strings.Contains(body, "not ready") {
		t.Errorf("before SetPTZ: got %d %s", status, body)
	}
	s.SetPTZ(ptz)

	move := `<x:ContinuousMove xmlns:tt="http://www.onvif.org/ver10/schema"><x:ProfileToken>main</x:ProfileToken>` +
		`<x:Velocity><tt:PanTilt x="0.5" y="0.1"/></x:Velocity><x:Timeout>PT0.05S</x:Timeout></x:ContinuousMove>`
	post(t, port, soapReq(nsPTZ, move, ""))
	if got := ptz.last(); got != fmt.Sprintf("rotate garage %d 5", wyzectl.RotationRight) {
		t.Errorf("continuous move: %q", got)
	}
	time.Sleep(200 * time.Millisecond)
	if got := ptz.last(); got != fmt.Sprintf("rotate garage %d 1", wyzectl.RotationStop) {
		t.Errorf("timeout did not stop the move: %q", got)
	}

	abs := `<x:AbsoluteMove xmlns:tt="http://www.onvif.org/ver10/schema"><x:ProfileToken>main</x:ProfileToken>` +
		`<x:Position><tt:PanTilt x="-1" y="1"/></x:Position></x:AbsoluteMove>`
	post(t, port, soapReq(nsPTZ, abs, ""))
	if got := ptz.last(); got != "goto garage 0 359" {
		t.Errorf("absolute move: %q", got)
	}

	rel := `<x:RelativeMove xmlns:tt="http://www.onvif.org/ver10/schema"><x:ProfileToken>main</x:ProfileToken>` +
		`<x:Translation><tt:PanTilt x="0.5" y="0"/></x:Translation></x:RelativeMove>`
	post(t, port, soapReq(nsPTZ, rel, ""))
	if got := ptz.last(); got != "goto garage 90 90" {
		t.Errorf("relative move: %q", got)
	}

	post(t, port, soapReq(nsPTZ, `<x:GotoHomePosition/>`, ""))
	if got := ptz.last(); got != "home garage" {
		t.Errorf("home: %q", got)
	}

	_, body = post(t, port, soapReq(nsPTZ, `<x:GetStatus><x:ProfileToken>main</x:ProfileToken></x:GetStatus>`, ""))
	if !strings.Contains(body, `x="-0.0028" y="0.0000"`) {
		t.Errorf("status: %s", body)
	}
}

// A camera with no position turns one step on one axis.
func TestRelativeMoveWithoutPosition(t *testing.T) {
	s := newTestServer(t, testCams, "", "")
	port := devURL(t, s, "garage")
	ptz := &fakePTZ{posErr: wyzectl.ErrNoPosition}
	s.SetPTZ(ptz)
	for _, tt := range []struct{ x, y, want string }{
		{"0.1", "0", fmt.Sprintf("step garage %d 18", wyzectl.RotationRight)},
		{"-0.1", "0.1", fmt.Sprintf("step garage %d 18", wyzectl.RotationLeft)},
		{"0", "0.1", fmt.Sprintf("step garage %d 9", wyzectl.RotationUp)},
		{"0.1", "-0.5", fmt.Sprintf("step garage %d 45", wyzectl.RotationDown)},
		{"-9", "0", fmt.Sprintf("step garage %d 359", wyzectl.RotationLeft)},
		{"0", "0", fmt.Sprintf("rotate garage %d 1", wyzectl.RotationStop)},
	} {
		status, body := post(t, port, soapReq(nsPTZ, `<x:RelativeMove xmlns:tt="http://www.onvif.org/ver10/schema">`+
			`<x:ProfileToken>main</x:ProfileToken><x:Translation><tt:PanTilt x="`+tt.x+`" y="`+tt.y+`"/></x:Translation>`+
			`</x:RelativeMove>`, ""))
		if got := ptz.last(); status != http.StatusOK || got != tt.want {
			t.Errorf("%s, %s: %d %q, want %q: %s", tt.x, tt.y, status, got, tt.want, body)
		}
	}

	ptz.posErr = wyzectl.ErrCameraOffline
	if status, _ := post(t, port, soapReq(nsPTZ, `<x:RelativeMove xmlns:tt="http://www.onvif.org/ver10/schema">`+
		`<x:Translation><tt:PanTilt x="0.1" y="0"/></x:Translation></x:RelativeMove>`, "")); status == http.StatusOK {
		t.Error("no fault for a camera that does not stream")
	}
}

func TestVelocityToAction(t *testing.T) {
	tests := []struct {
		x, y  float64
		dir   wyzectl.RotationDirection
		speed uint8
	}{
		{0, 0, wyzectl.RotationStop, 1},
		{1, 0, wyzectl.RotationRight, 9},
		{-0.3, 0.1, wyzectl.RotationLeft, 3},
		{0.1, 0.5, wyzectl.RotationUp, 5},
		{0, -0.02, wyzectl.RotationDown, 1},
		{5, 0, wyzectl.RotationRight, 9},
	}
	for _, tt := range tests {
		dir, speed := velocityToAction(tt.x, tt.y)
		if dir != tt.dir || speed != tt.speed {
			t.Errorf("(%v,%v): got %v/%d, want %v/%d", tt.x, tt.y, dir, speed, tt.dir, tt.speed)
		}
	}
}

func TestPositionMapping(t *testing.T) {
	if v, h := toWyze(1, -1); v != 180 || h != 0 {
		t.Errorf("right and down: got v=%d h=%d", v, h)
	}
	if v, h := toWyze(0, 0); v != 90 || h != 180 {
		t.Errorf("center: got v=%d h=%d", v, h)
	}
	x, y := fromWyze(wyzectl.PTZPosition{Vertical: 0, Horizontal: 359})
	if x != -1 || y != 1 {
		t.Errorf("left and up: got %v,%v", x, y)
	}
	if v, h := relativeTarget(wyzectl.PTZPosition{Vertical: 10, Horizontal: 350}, -1, 1); v != 0 || h != 359 {
		t.Errorf("relative clamp: got v=%d h=%d", v, h)
	}
}

func TestParseDuration(t *testing.T) {
	tests := map[string]time.Duration{
		"PT5S":    5 * time.Second,
		"PT0.5S":  500 * time.Millisecond,
		"PT1M30S": 90 * time.Second,
		"P1DT1H":  25 * time.Hour,
	}
	for in, want := range tests {
		if got, ok := parseDuration(in); !ok || got != want {
			t.Errorf("%s: got %v %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "P", "PT", "5S", "P1Y"} {
		if _, ok := parseDuration(bad); ok {
			t.Errorf("%q: want not ok", bad)
		}
	}
}

func TestDeviceUUID(t *testing.T) {
	a := deviceUUID("AA:BB:CC:DD:EE:01")
	if a != deviceUUID("aabbccddee01") {
		t.Error("UUID depends on MAC formatting")
	}
	if a == deviceUUID("aabbccddee02") {
		t.Error("two MACs share a UUID")
	}
	if len(a) != 36 || a[14] != '5' || !strings.ContainsRune("89ab", rune(a[19])) {
		t.Errorf("not a v5 UUID: %s", a)
	}
}

func TestColonMAC(t *testing.T) {
	if got := colonMAC("AABBCCDDEE01"); got != "aa:bb:cc:dd:ee:01" {
		t.Errorf("got %s", got)
	}
	got := colonMAC("GW_GC1_short")
	if len(got) != 17 || got == colonMAC("other") {
		t.Errorf("derived MAC: %s", got)
	}
}

func TestOwnPort(t *testing.T) {
	own := freePort(t)
	var mu sync.Mutex
	ports := map[string]int{"garage": own}
	s := newTestServer(t, testCams, "", "")
	s.cfg.OwnPort = func(name string) (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		p, ok := ports[name]
		return p, ok
	}
	s.Sync()

	want := strconv.Itoa(own) + "/onvif/device_service"
	if got := s.Devices()["garage"]; got != want {
		t.Fatalf("garage: got %s, want %s", got, want)
	}
	_, body := post(t, devURL(t, s, "garage"), soapReq(nsDevice, `<x:GetCapabilities/>`, ""))
	if !strings.Contains(body, "http://127.0.0.1:"+strconv.Itoa(own)+"/onvif/media_service") {
		t.Errorf("own port XAddrs: %s", body)
	}
	// front_door stays on the shared port.
	if got := s.Devices()["front_door"]; !strings.HasPrefix(got, strconv.Itoa(s.cfg.Port)+"/onvif/front_door/") {
		t.Errorf("front_door: %s", got)
	}

	// Dropping the override closes the own port.
	mu.Lock()
	delete(ports, "garage")
	mu.Unlock()
	s.Sync()
	if got := s.Devices()["garage"]; !strings.HasPrefix(got, strconv.Itoa(s.cfg.Port)+"/") {
		t.Errorf("after override removed: %s", got)
	}
	if _, err := http.Post("http://127.0.0.1:"+strconv.Itoa(own)+"/onvif/device_service", "application/soap+xml", strings.NewReader("")); err == nil {
		t.Error("own port still open")
	}
}

func TestNoCameraInPathWarnsOnce(t *testing.T) {
	var buf bytes.Buffer
	s := New(Config{Cameras: func() []Camera { return nil }}, zerolog.New(&buf))
	for range 2 {
		w := httptest.NewRecorder()
		s.serveShared(w, httptest.NewRequest("POST", "/onvif/device_service", nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("status %d", w.Code)
		}
	}
	if n := strings.Count(buf.String(), "ONVIF_CAMERA_PORTS"); n != 1 {
		t.Errorf("%d warnings, want 1: %s", n, buf.String())
	}
}

func TestCameraPorts(t *testing.T) {
	saved := map[string]int{}
	own := map[string]int{}
	saves := 0
	run := func(base int, cams []Camera) (map[string]int, *Server) {
		s := New(Config{
			Port:        base,
			Cameras:     func() []Camera { return append([]Camera(nil), cams...) },
			OwnPort:     func(name string) (int, bool) { p, ok := own[name]; return p, ok },
			CameraPorts: true,
			SavedPorts:  saved,
			SavePorts:   func(m map[string]int) { saved = m; saves++ },
		}, zerolog.Nop())
		s.Sync()
		s.Sync()
		got := map[string]int{}
		for name, d := range s.Devices() {
			port, path, _ := strings.Cut(d, "/")
			if path != "onvif/device_service" {
				t.Errorf("%s: path %s", name, path)
			}
			got[name], _ = strconv.Atoi(port)
		}
		return got, s
	}
	// stop waits until the ports are free again: the listener closes in the
	// goroutine of the server.
	stop := func(s *Server, ports map[string]int) {
		s.stopAll()
		for _, p := range ports {
			for range 200 {
				ln, err := net.Listen("tcp", ":"+strconv.Itoa(p))
				if err == nil {
					_ = ln.Close()
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
	base := freePort(t)
	if base > 65535-maxCameraPorts-1 {
		base -= 2 * maxCameraPorts
	}

	garage := testCams[1]
	first, s := run(base, testCams[1:2])
	stop(s, first)
	if first[garage.Name] <= base || saves != 1 {
		t.Fatalf("ports %v, base %d, saves %d", first, base, saves)
	}

	// A new camera that sorts first does not move the known one.
	second, s := run(base, testCams[:2])
	stop(s, second)
	front := testCams[0].Name
	if second[garage.Name] != first[garage.Name] || second[front] <= base || second[front] == second[garage.Name] || saves != 2 {
		t.Fatalf("ports %v after %v, saves %d", second, first, saves)
	}

	// A camera that is gone keeps its port for its return.
	third, s := run(base, testCams[1:2])
	stop(s, third)
	if third[garage.Name] != first[garage.Name] || saved[normalizeMAC(testCams[0].MAC)] != second[front] || saves != 2 {
		t.Fatalf("ports %v, saved %v, saves %d", third, saved, saves)
	}

	// The user's port wins, also over the saved port of another camera.
	own[front] = first[garage.Name]
	fourth, s := run(base, testCams[:2])
	stop(s, fourth)
	if fourth[front] != own[front] || fourth[garage.Name] == own[front] || fourth[garage.Name] <= base {
		t.Fatalf("ports %v, own %v", fourth, own)
	}
}

func TestSetPort(t *testing.T) {
	var saved map[string]int
	fixed := freePort(t)
	cams := append([]Camera{{Name: "fixed", MAC: "AABBCCDDEE09"}}, testCams...)
	s := newTestServer(t, cams, "", "", func(c *Config) {
		c.CameraPorts = true
		c.SavePorts = func(m map[string]int) { saved = m }
		c.OwnPort = func(name string) (int, bool) { return fixed, name == "fixed" }
	})
	portOf := func(name string) int {
		p, _, _ := strings.Cut(s.Devices()[name], "/")
		n, _ := strconv.Atoi(p)
		return n
	}
	garage, front := portOf("garage"), portOf("front_door")

	next := freePort(t)
	if err := s.SetPort("garage", next); err != nil {
		t.Fatal(err)
	}
	if portOf("garage") != next || saved[normalizeMAC(testCams[1].MAC)] != next {
		t.Errorf("port %d, saved %v, want %d", portOf("garage"), saved, next)
	}
	if code, _ := post(t, devURL(t, s, "garage"), soapReq(nsDevice, `<x:GetSystemDateAndTime/>`, "")); code != http.StatusOK {
		t.Errorf("the new port answers %d", code)
	}
	if _, err := http.Get("http://127.0.0.1:" + strconv.Itoa(garage)); err == nil {
		t.Error("the old port is still open")
	}

	busy, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	for name, tc := range map[string]struct {
		device string
		port   int
	}{
		"another camera's": {"garage", front},
		"a fixed one":      {"garage", fixed},
		"the shared one":   {"garage", s.cfg.Port},
		"busy":             {"garage", busy.Addr().(*net.TCPAddr).Port},
		"out of range":     {"garage", 65536},
		"fixed device":     {"fixed", freePort(t)},
	} {
		if err := s.SetPort(tc.device, tc.port); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if err := s.SetPort("attic", next); !errors.Is(err, ErrNoDevice) {
		t.Errorf("unknown device: %v", err)
	}
	if portOf("garage") != next || portOf("front_door") != front || portOf("fixed") != fixed {
		t.Errorf("a refused change moved a device: %v", s.Devices())
	}

	if err := s.SetPort("garage", 0); err != nil {
		t.Fatal(err)
	}
	if p := portOf("garage"); p <= s.cfg.Port || p > s.cfg.Port+maxCameraPorts || p == front {
		t.Errorf("automatic port %d, shared %d", p, s.cfg.Port)
	}
}

func TestReservedPorts(t *testing.T) {
	webui, rtsp := freePort(t), freePort(t)
	key := normalizeMAC(testCams[1].MAC)
	var next int
	s := newTestServer(t, testCams, "", "", func(c *Config) {
		next = c.Port + 1
		c.CameraPorts = true
		c.Reserved = map[int]string{webui: "the WebUI", rtsp: "RTSP", next: "WebRTC"}
		c.SavedPorts = map[string]int{key: rtsp}
		c.OwnPort = func(name string) (int, bool) { return webui, name == "front_door" }
	})
	for name, d := range s.Devices() {
		p, _, _ := strings.Cut(d, "/")
		if n, _ := strconv.Atoi(p); n <= next {
			t.Errorf("%s is on port %s", name, p)
		}
	}
	for _, name := range []string{"garage", "front_door"} {
		if err := s.SetPort(name, webui); err == nil || !strings.Contains(err.Error(), "the WebUI") {
			t.Errorf("%s: %v, want an error that names the WebUI", name, err)
		}
	}
	s = New(Config{Port: webui, Reserved: map[int]string{webui: "the WebUI"}}, zerolog.Nop())
	if err := s.Start(); err == nil {
		s.stopAll()
		t.Error("the shared port took the port of the WebUI")
	}
}

func TestOwnPortBusy(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := ln.Addr().(*net.TCPAddr).Port
	s := newTestServer(t, testCams[:1], "", "")
	s.cfg.OwnPort = func(string) (int, bool) { return busy, true }
	s.Sync()
	if got := s.Devices()["front_door"]; !strings.HasPrefix(got, strconv.Itoa(s.cfg.Port)+"/onvif/front_door/") {
		t.Errorf("busy own port: got %s, want the shared port", got)
	}
}

func TestCameraLeaves(t *testing.T) {
	cams := append([]Camera(nil), testCams...)
	s := New(Config{Port: freePort(t), Cameras: func() []Camera { return cams }}, zerolog.Nop())
	s.Sync()
	defer s.stopAll()
	cams = cams[:1]
	s.Sync()
	if _, ok := s.Devices()["garage"]; ok {
		t.Error("garage still served")
	}
}

func TestProbeMatching(t *testing.T) {
	if !typesMatch("") || !typesMatch("dn:NetworkVideoTransmitter") || !typesMatch("tds:Device dn:NetworkVideoTransmitter") {
		t.Error("ONVIF types must match")
	}
	if typesMatch("wsdp:Device dn:Printer") {
		t.Error("printer probe matched")
	}
	have := []string{"onvif://www.onvif.org/type/ptz", "onvif://www.onvif.org/name/Garage"}
	if !scopesMatch(nil, have) || !scopesMatch([]string{"onvif://www.onvif.org/type"}, have) {
		t.Error("scope prefix must match")
	}
	if scopesMatch([]string{"onvif://www.onvif.org/name/Gar"}, have) {
		t.Error("partial segment matched")
	}
}

func TestDiscoveryHost(t *testing.T) {
	// A probe gets an address on the client's network, never the public
	// name in HostIP.
	s := newTestServer(t, testCams[:1], "", "")
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	w := &discovery{srv: s, log: zerolog.Nop(), conn: server}
	w.handle([]byte(soapReq(nsWSD, `<x:Probe/>`, "")), client.LocalAddr().(*net.UDPAddr))
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 65536)
	n, _, err := client.ReadFromUDP(buf)
	if err != nil {
		t.Fatal(err)
	}
	if msg := string(buf[:n]); !strings.Contains(msg, "<d:XAddrs>http://127.0.0.1:") {
		t.Errorf("probe match: %s", msg)
	}

	if h := w.helloHost(); net.ParseIP(h) == nil {
		t.Errorf("Hello host %q is not an IP address", h)
	}
	s.cfg.HostIP = "192.0.2.10"
	if h := w.helloHost(); h != "192.0.2.10" {
		t.Errorf("Hello host = %q, want HostIP", h)
	}
}

func TestDiscoveryMessages(t *testing.T) {
	s := newTestServer(t, testCams, "", "")
	w := &discovery{srv: s, log: zerolog.Nop()}
	for _, d := range s.snapshot() {
		for _, msg := range []string{
			w.message("ProbeMatches", "urn:uuid:1", wsdAnonymous, `<d:ProbeMatches><d:ProbeMatch>`+w.endpoint(d, "192.0.2.10")+`</d:ProbeMatch></d:ProbeMatches>`),
			w.message("Hello", "", wsdTo, `<d:Hello>`+w.endpoint(d, "192.0.2.10")+`</d:Hello>`),
		} {
			env, err := parseEnvelope([]byte(msg))
			if err != nil {
				t.Fatalf("not well-formed: %v\n%s", err, msg)
			}
			if got := env.op.find("Address").value(); got != "urn:uuid:"+d.uuid {
				t.Errorf("address %q, want %s", got, d.uuid)
			}
			want := "http://192.0.2.10:" + strconv.Itoa(s.cfg.Port) + "/onvif/" + d.camera().Name + "/device_service"
			if got := env.op.find("XAddrs").value(); got != want {
				t.Errorf("XAddrs %q, want %q", got, want)
			}
		}
	}
}
