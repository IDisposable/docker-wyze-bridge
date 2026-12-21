// Package onvif serves each camera as its own ONVIF device: Device,
// Media, Media2 and PTZ services, and WS-Discovery on UDP 3702. All
// cameras share one port, each under /onvif/<cam_name>/. A camera can
// also have a port of its own, for clients that ignore the XAddr path.
package onvif

import (
	"context"
	"errors"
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
	PTZ       bool // pan/tilt control is available
	SD        bool // the stream is the SD substream
}

// PTZ moves pan/tilt cameras. wyzectl.Client implements it.
type PTZ interface {
	RotateByAction(ctx context.Context, cam string, dir wyzectl.RotationDirection, speed uint8) error
	SetPTZPosition(ctx context.Context, cam string, vertical uint8, horizontal uint16) error
	GetPTZPosition(ctx context.Context, cam string) (wyzectl.PTZPosition, error)
	ResetRotation(ctx context.Context, cam string) error
}

// Config configures the server.
type Config struct {
	Port      int  // shared port; cameras are at /onvif/<cam_name>/
	Discovery bool // answer WS-Discovery probes and announce devices
	Username  string
	Password  string
	HostIP    string // address put in URIs; empty uses the address the client dialed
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

	mu      sync.Mutex
	shared  *http.Server
	devices map[string]*device // keyed by normalized MAC
	failed  map[string]int     // own ports that failed, so the warning shows once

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
	return &Server{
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
	cams := s.cfg.Cameras()
	sort.Slice(cams, func(i, j int) bool { return cams[i].Name < cams[j].Name })

	s.mu.Lock()
	defer s.mu.Unlock()

	seen := make(map[string]bool, len(cams))
	for _, c := range cams {
		k := normalizeMAC(c.MAC)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		want := 0
		if s.cfg.OwnPort != nil {
			if p, ok := s.cfg.OwnPort(c.Name); ok && p > 0 && p != s.cfg.Port {
				want = p
			}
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
					s.log.Warn().Err(err).Str("cam", c.Name).Int("port", want).Msg("ONVIF_PORT_<CAM> is busy; the camera stays on the shared port")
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
	d.stopMove()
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
