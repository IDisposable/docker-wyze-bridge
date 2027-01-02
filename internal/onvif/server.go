// Package onvif serves each camera as its own ONVIF device: Device,
// Media, Media2 and PTZ services, and WS-Discovery on UDP 3702. All
// cameras share one port, each under /onvif/<cam_name>/. A camera can
// also have a port of its own, for clients that ignore the XAddr path.
package onvif

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// Camera is what the ONVIF server needs to know about one camera.
type Camera struct {
	Name      string // go2rtc stream name; also the RTSP and ONVIF path
	Nickname  string
	Model     string
	ModelName string
	MAC       string
	Firmware  string
	PTZ       bool   // pan/tilt control is available
	PTZName   string // camera that takes the pan/tilt; empty is Name
	SD        bool   // the stream is in SD
	Width     int    // nominal width of the stream; 0 is that of SD or HD
	Audio     Audio  // sound of the stream
}

// PTZ moves pan/tilt cameras. wyzectl.Client implements it. A camera that
// does not report its position gives wyzectl.ErrNoPosition.
type PTZ interface {
	RotateByAction(ctx context.Context, cam string, dir wyzectl.RotationDirection, speed uint8) error
	SetPTZPosition(ctx context.Context, cam string, vertical uint8, horizontal uint16) error
	GetPTZPosition(ctx context.Context, cam string) (wyzectl.PTZPosition, error)
	// Step turns the camera about deg degrees in a direction of the picture.
	Step(ctx context.Context, cam string, dir wyzectl.RotationDirection, deg int) error
	ResetRotation(ctx context.Context, cam string) error
	// PTZSwap has the axes whose positions run the other way in the picture.
	// RotateByAction takes the directions of the picture.
	PTZSwap(ctx context.Context, cam string) wyzectl.Swap
}

// Config configures the server.
type Config struct {
	Port      int  // shared port; cameras are at /onvif/<cam_name>/
	Discovery bool // answer WS-Discovery probes and announce devices
	Username  string
	Password  string
	HostIP    string // address put in URIs when a client's request names no host
	RTSPHost  string // RTSP server host when it is not this host (external go2rtc)
	RTSPPort  int
	// RTSPUser and RTSPPass go into the stream URI. Some NVRs (UniFi
	// Protect) do not send the ONVIF user to RTSP on their own. Set them
	// only to the ONVIF user, so a client gets no credential it did not
	// already give.
	RTSPUser string
	RTSPPass string
	// SnapshotURI returns the JPEG snapshot URI for a stream, given the
	// host the client dialed.
	SnapshotURI func(host, stream string) string
	// OwnPort returns a port of its own for a camera, if it has one.
	OwnPort func(name string) (int, bool)
	// CameraPorts gives each camera without an OwnPort the next free port
	// above Port. SavedPorts has the ports of the last run by MAC, and
	// SavePorts stores a change: an NVR must find a camera at the same port.
	CameraPorts bool
	SavedPorts  map[string]int
	SavePorts   func(map[string]int)
	// Reserved names the other services of the bridge by TCP port. ONVIF
	// never takes these ports, also not while the service is down.
	Reserved map[int]string
	// Cameras lists the cameras to serve.
	Cameras func() []Camera
	Version string
}

// Server is the ONVIF server.
type Server struct {
	cfg    Config
	log    zerolog.Logger
	ptz    atomic.Pointer[ptzHolder]
	nonces nonceCache
	lost   sync.Map // clients that asked for no camera, so the warning shows once
	movers sync.Map // *mover by the camera that takes the pan/tilt

	saveMu sync.Mutex // taken before mu

	mu      sync.Mutex
	shared  *http.Server
	devices map[string]*device // keyed by normalized MAC
	failed  map[string]int     // own ports that failed, so the warning shows once
	ports   map[string]int     // CameraPorts by normalized MAC, also of cameras that are gone

	wsd      *discovery
	instance int64
}

type ptzHolder struct{ PTZ }

// New makes a server. Call Run, or Start and Sync, to serve.
func New(cfg Config, log zerolog.Logger) *Server {
	if cfg.Port <= 0 {
		cfg.Port = 8600
	}
	if cfg.RTSPPort <= 0 {
		cfg.RTSPPort = 8554
	}
	ports := maps.Clone(cfg.SavedPorts)
	if ports == nil {
		ports = make(map[string]int)
	}
	return &Server{
		ports:    ports,
		cfg:      cfg,
		log:      log,
		devices:  make(map[string]*device),
		failed:   make(map[string]int),
		instance: time.Now().Unix(),
	}
}

// SetPTZ attaches the pan/tilt controller. Nil detaches it.
func (s *Server) SetPTZ(p PTZ) {
	if p == nil {
		s.ptz.Store(nil)
		return
	}
	s.ptz.Store(&ptzHolder{p})
}

func (s *Server) ptzCtl() PTZ {
	if h := s.ptz.Load(); h != nil {
		return h.PTZ
	}
	return nil
}

// Start opens the shared port.
func (s *Server) Start() error {
	if err := s.reserved(s.cfg.Port); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(s.cfg.Port))
	if err != nil {
		return err
	}
	srv := newHTTPServer(http.HandlerFunc(s.serveShared))
	s.mu.Lock()
	s.shared = srv
	s.mu.Unlock()
	safe.Go("onvif serve", func() { s.serve(srv, ln, "shared port") })
	return nil
}

// Run serves until ctx ends. It syncs the devices with the cameras
// every interval.
func (s *Server) Run(ctx context.Context, interval time.Duration) {
	if err := s.Start(); err != nil {
		s.log.Error().Err(err).Int("port", s.cfg.Port).Msg("ONVIF can't listen on ONVIF_PORT; only cameras with ONVIF_PORT_<CAM> are served")
	}
	if s.cfg.Discovery {
		d, err := newDiscovery(s, s.log)
		if err != nil {
			s.log.Warn().Err(err).Msg("WS-Discovery is off; add the cameras by URL")
		} else {
			s.mu.Lock()
			s.wsd = d
			s.mu.Unlock()
			go safe.Loop(ctx, "ws-discovery", d.run)
		}
	}
	safe.Call("onvif sync", s.Sync)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.stopAll()
			return
		case <-t.C:
			safe.Call("onvif sync", s.Sync)
		}
	}
}

func newHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           safe.Handler("onvif", h),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
	}
}

func (s *Server) serve(srv *http.Server, ln net.Listener, what string) {
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		s.log.Warn().Err(err).Msg("ONVIF " + what + " stopped")
	}
}

// serveShared routes /onvif/<cam_name or MAC>/<service> to the device.
// The service part does not matter: dispatch is by the namespace of
// the request.
func (s *Server) serveShared(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/onvif/")
	key, _, _ := strings.Cut(rest, "/")
	if key, err := url.PathUnescape(key); ok && err == nil {
		if d := s.lookup(key); d != nil {
			d.ServeHTTP(w, r)
			return
		}
	}
	// Protect shows this reply as "Invalid credentials".
	client, _, _ := net.SplitHostPort(r.RemoteAddr)
	if _, seen := s.lost.LoadOrStore(client, true); !seen {
		s.log.Warn().Str("client", client).Str("path", r.URL.Path).
			Msg("ONVIF request on the shared port with no camera in the path; for a client that takes only a host and a port, set ONVIF_CAMERA_PORTS or ONVIF_PORT_<CAM>")
	}
	http.Error(w, "no ONVIF device here; use /onvif/<cam_name>/device_service", http.StatusNotFound)
}

func (s *Server) lookup(key string) *device {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.devices {
		if strings.EqualFold(d.camera().Name, key) {
			return d
		}
	}
	if m := normalizeMAC(key); len(m) == 12 {
		return s.devices[m]
	}
	return nil
}

// Devices returns each camera's device service URL path, with
// "<port>" in front for the port it is on, by camera name.
func (s *Server) Devices() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.devices))
	for _, d := range s.devices {
		port, path := d.endpoint()
		out[d.camera().Name] = strconv.Itoa(port) + path
	}
	return out
}

// Sync adds a device for each new camera, updates the known ones and
// removes the devices of cameras that are gone.
func (s *Server) Sync() {
	if s.sync() {
		s.savePorts()
	}
}

// savePorts stores the current ports. saveMu keeps two saves in order.
func (s *Server) savePorts() {
	if s.cfg.SavePorts == nil {
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	ports := maps.Clone(s.ports)
	s.mu.Unlock()
	s.cfg.SavePorts(ports)
}

// ErrNoDevice is the SetPort error for a name with no ONVIF device.
var ErrNoDevice = errors.New("no such ONVIF device")

// SetPort moves a device to another port of its own and saves it. Port 0
// goes back to the next free port. It needs CameraPorts.
func (s *Server) SetPort(name string, port int) error {
	switch {
	case !s.cfg.CameraPorts:
		return errors.New("ONVIF_CAMERA_PORTS is off")
	case port < 0 || port > 65535:
		return fmt.Errorf("port %d is not between 1 and 65535", port)
	case port == s.cfg.Port:
		return fmt.Errorf("port %d is the port for all cameras", port)
	case s.ownPort(name) != 0:
		return fmt.Errorf("the configuration sets the port of %s", name)
	}
	if err := s.reserved(port); err != nil {
		return err
	}
	for _, c := range s.cfg.Cameras() {
		if port != 0 && s.ownPort(c.Name) == port {
			return fmt.Errorf("port %d belongs to %s", port, c.Name)
		}
	}
	if err := s.changePort(name, port); err != nil {
		return err
	}
	s.sync()
	s.savePorts()
	return nil
}

// changePort puts the new port in s.ports, for sync to open.
func (s *Server) changePort(name string, port int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var key string
	for k, d := range s.devices {
		if d.camera().Name == name {
			key = k
		}
	}
	d := s.devices[key]
	if d == nil {
		return ErrNoDevice
	}
	if port == 0 {
		// Close the old port first, so that it is free for the choice.
		if d.own != nil {
			_ = d.own.Close()
			d.own = nil
			d.setPort(0)
		}
		d.want = 0
		delete(s.ports, key)
		return nil
	}
	if port == d.ownPort() {
		return nil
	}
	for k, p := range s.ports {
		if p != port || k == key {
			continue
		}
		if other := s.devices[k]; other != nil {
			return fmt.Errorf("port %d belongs to %s", port, other.camera().Name)
		}
		delete(s.ports, k) // of a camera that is gone
	}
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return fmt.Errorf("port %d is not free: %w", port, err)
	}
	_ = ln.Close()
	s.ports[key] = port
	return nil
}

// reserved returns an error for a port that another service of the bridge has.
func (s *Server) reserved(port int) error {
	if name, ok := s.cfg.Reserved[port]; ok {
		return fmt.Errorf("port %d is the port of %s", port, name)
	}
	return nil
}

// ownPort is the port the user gave the camera, or 0 for none or one that
// it can't have.
func (s *Server) ownPort(name string) int {
	if s.cfg.OwnPort != nil {
		if p, ok := s.cfg.OwnPort(name); ok && p > 0 && p != s.cfg.Port && s.reserved(p) == nil {
			return p
		}
	}
	return 0
}

// maxCameraPorts is the size of the CameraPorts range above Port.
const maxCameraPorts = 200

// cameraPort is the CameraPorts port of a device: the saved one, else the
// next free one. taken has the ports the user gave to cameras. It returns 0
// when the range is full, and must run with s.mu held.
func (s *Server) cameraPort(key string, taken map[int]bool) (port int, isNew bool) {
	last := min(s.cfg.Port+maxCameraPorts, 65535)
	if p := s.ports[key]; p > 0 && p != s.cfg.Port && !taken[p] && s.reserved(p) == nil {
		return p, false
	}
	used := maps.Clone(taken)
	for _, p := range s.ports {
		used[p] = true
	}
	for p := s.cfg.Port + 1; p <= last; p++ {
		if used[p] || s.reserved(p) != nil {
			continue
		}
		ln, err := net.Listen("tcp", ":"+strconv.Itoa(p))
		if err != nil {
			continue
		}
		_ = ln.Close()
		s.ports[key] = p
		return p, true
	}
	return 0, false
}

// sync does the work of Sync. It reports if it gave a device a new port.
func (s *Server) sync() (newPorts bool) {
	cams := s.cfg.Cameras()
	sort.Slice(cams, func(i, j int) bool { return cams[i].Name < cams[j].Name })
	taken := make(map[int]bool)
	for _, c := range cams {
		if p := s.ownPort(c.Name); p != 0 {
			taken[p] = true
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	seen := make(map[string]bool, len(cams))
	for _, c := range cams {
		k := normalizeMAC(c.MAC)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		want := s.ownPort(c.Name)
		if want == 0 && s.cfg.CameraPorts {
			var isNew bool
			want, isNew = s.cameraPort(k, taken)
			newPorts = newPorts || isNew
		}

		d, ok := s.devices[k]
		if !ok {
			d = &device{srv: s, uuid: deviceUUID(c.MAC)}
			d.setCamera(c)
			s.devices[k] = d
		} else {
			d.setCamera(c)
		}
		changed := !ok
		if d.want != want {
			if d.own != nil {
				_ = d.own.Close()
				d.own = nil
				d.setPort(0)
			}
			d.want = want
			changed = true
		}
		if want != 0 && d.own == nil {
			if err := s.openOwnPort(d, want); err != nil {
				if s.failed[k] != want {
					s.failed[k] = want
					s.log.Warn().Err(err).Str("cam", c.Name).Int("port", want).Msg("the camera's own ONVIF port is busy; the camera stays on the shared port")
				}
			} else {
				delete(s.failed, k)
				changed = true
			}
		}
		if changed {
			port, path := d.endpoint()
			s.log.Info().Str("cam", c.Name).Int("port", port).Str("path", path).Str("uuid", d.uuid).Msg("ONVIF device up")
			if s.wsd != nil {
				s.wsd.hello(d)
			}
		}
	}

	for k, d := range s.devices {
		if !seen[k] {
			s.removeDevice(k, d)
		}
	}
	return newPorts
}

// openOwnPort must run with s.mu held.
func (s *Server) openOwnPort(d *device, port int) error {
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return err
	}
	d.own = newHTTPServer(d)
	d.setPort(port)
	own, what := d.own, "port of "+d.camera().Name
	safe.Go("onvif serve", func() { s.serve(own, ln, what) })
	return nil
}

// removeDevice must run with s.mu held.
func (s *Server) removeDevice(key string, d *device) {
	if s.wsd != nil {
		s.wsd.bye(d)
	}
	if d.own != nil {
		_ = d.own.Close()
	}
	delete(s.devices, key)
	s.log.Info().Str("cam", d.camera().Name).Msg("ONVIF device down")
}

func (s *Server) stopAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, d := range s.devices {
		s.removeDevice(k, d)
	}
	if s.shared != nil {
		_ = s.shared.Close()
		s.shared = nil
	}
}

// snapshot returns the devices for WS-Discovery.
func (s *Server) snapshot() []*device {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*device, 0, len(s.devices))
	for _, d := range s.devices {
		out = append(out, d)
	}
	return out
}
