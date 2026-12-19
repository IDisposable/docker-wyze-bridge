package onvif

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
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
	return nil
}

func (f *fakePTZ) SetPTZPosition(_ context.Context, cam string, v uint8, h uint16) error {
	f.record(fmt.Sprintf("goto %s %d %d", cam, v, h))
	return nil
}

func (f *fakePTZ) GetPTZPosition(_ context.Context, cam string) (wyzectl.PTZPosition, error) {
	return f.pos, nil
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
		HostIP:   "192.0.2.10",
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
	if !strings.Contains(body, "rtsp://viewer:p%40ss@192.0.2.10:8554/front_door") {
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
	if !strings.Contains(body, "http://192.0.2.10:"+port+"/onvif/garage/media_service") ||
		!strings.Contains(body, "http://192.0.2.10:"+port+"/onvif/garage/ptz_service") {
		t.Errorf("capabilities XAddrs: %s", body)
	}
	_, body = post(t, devURL(t, s, "front_door"), soapReq(nsMedia, `<x:GetStreamUri><x:ProfileToken>main</x:ProfileToken></x:GetStreamUri>`, ""))
	if !strings.Contains(body, "rtsp://192.0.2.10:8554/front_door") {
		t.Errorf("stream URI: %s", body)
	}
	_, body = post(t, devURL(t, s, "garage"), soapReq(nsMedia2, `<x:GetSnapshotUri><x:ProfileToken>main</x:ProfileToken></x:GetSnapshotUri>`, ""))
	if !strings.Contains(body, "http://192.0.2.10:1984/api/frame.jpeg?src=garage") {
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
			"GetSnapshotUri", "GetAudioSources", "GetGuaranteedNumberOfVideoEncoderInstances"},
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
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- cache.use([]byte("0123456789abcdef"), now.Add(time.Minute), now)
		}()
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
	if !strings.Contains(body, "http://192.0.2.10:"+strconv.Itoa(own)+"/onvif/media_service") {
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
