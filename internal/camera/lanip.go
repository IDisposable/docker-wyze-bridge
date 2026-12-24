package camera

import (
	"context"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/lanresolve"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// LANResolver is the slice of internal/lanresolve the manager uses.
// It's an interface so tests can script answers without a network.
type LANResolver interface {
	// Resolve finds the address the camera's MAC is answering from.
	Resolve(ctx context.Context, t lanresolve.Target) lanresolve.Result
	// Check asks whether mac still answers at ip. One probe, no sweep.
	Check(ctx context.Context, ip, mac string) (bool, error)
}

// SetLANResolver attaches the resolver that verifies TUTK cameras' LAN
// addresses before they're handed to go2rtc. nil (the default) keeps
// the pre-resolver behavior: the Wyze cloud's IP is used as-is.
func (m *Manager) SetLANResolver(r LANResolver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resolver = r
}

// OnLanIPChange registers a callback for the effective LAN address of
// a camera changing — either corrected away from a stale cloud IP, or
// reverted once the cloud caught up. Fires after the camera already
// reports the new address, so callbacks may read cam.GetInfo().
func (m *Manager) OnLanIPChange(fn func(cam *Camera, oldIP, newIP, source string)) {
	m.onLanIPChange = fn
}

// OnLanStatus registers a callback for every resolver outcome, verified
// or not, so the dashboard can show (and clear) its "not on this LAN?"
// hint as the sweep misses add up. Fires after the camera already
// reports the new status, so callbacks may read cam.Snapshot().
func (m *Manager) OnLanStatus(fn func(cam *Camera)) {
	m.onLanStatus = fn
}

func (m *Manager) lanResolver() LANResolver {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.resolver
}

// dozeWindow: a camera that answered ARP or sent video this recently
// and has now gone quiet is taken to be dozing on Wi-Fi rather than
// moved, so finding it again gets the cheap rungs only (its addresses,
// the caches) and no sweep. See lanresolve.Target.NoSweep.
const dozeWindow = 30 * time.Minute

// lanDialed reports whether a protocol reaches the camera at its LAN
// address: go2rtc dials TUTK cameras, gwell-proxy dials Gwell P2P ones. An
// RTSP camera takes its commands over TUTK.
func lanDialed(protocol string) bool {
	return protocol == "tutk" || protocol == "gwell" || protocol == "rtsp"
}

// reRegister adds the stream to go2rtc again so the next dial uses the
// camera's new address. A Gwell stream is left alone: its URL has no
// address, gwell-proxy reads the address from the shim on its next
// P2P connect, and a new PUT only drops the viewers.
func (m *Manager) reRegister(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	if _, protocol := m.streamSourceFor(cam); protocol == "gwell" {
		return
	}
	m.registerStream(ctx, go2rtc, cam)
}

// resolveLanIP verifies where a LAN-dialed camera is before it is
// dialed and updates the camera's effective address when the LAN
// disagrees with the cloud. Returns true when the effective address
// changed.
//
// An unverified result (camera unreachable, no engine) leaves the
// camera exactly as it was: the last verified override if there is
// one, otherwise the cloud IP — never worse than the old behavior.
func (m *Manager) resolveLanIP(ctx context.Context, cam *Camera) bool {
	return m.resolveLan(ctx, cam, false)
}

// resolveLan is resolveLanIP; now sweeps although the camera's last
// sweeps missed.
func (m *Manager) resolveLan(ctx context.Context, cam *Camera, now bool) bool {
	r := m.lanResolver()
	if r == nil {
		return false
	}
	cloud, resolved := cam.LanIPs()
	info := cam.GetInfo()
	if pin := cam.fixedIP(); pin != "" {
		// The operator said where the camera is; the ladder stays out
		// of it. One probe just keeps the "verified" line honest, and a
		// camera that doesn't answer at its pin isn't counted as absent
		// — that's the operator's call, and the pin may be for a
		// network ARP can't see.
		if ok, err := r.Check(ctx, pin, info.LanMAC()); err == nil && ok {
			cam.noteLanVerified("pinned")
		} else {
			cam.noteLanMisses(0)
			m.log.Debug().Err(err).Str("cam", cam.Name()).Str("ip", pin).Msg("pinned address didn't answer an ARP probe (using it anyway)")
		}
		if m.onLanStatus != nil {
			m.onLanStatus(cam)
		}
		return false
	}
	res := r.Resolve(ctx, lanresolve.Target{
		Name:    cam.Name(),
		MAC:     info.LanMAC(),
		CloudIP: cloud,
		LastIP:  resolved,
		NoSweep: cam.heardWithin(dozeWindow, time.Now()),

		SkipBackoff: now,
	})
	log := m.log.With().
		Str("cam", cam.Name()).
		Str("cloud_ip", cloud).
		Str("source", res.Source).
		Dur("took", res.Elapsed).
		Logger()
	if !res.Verified {
		cam.noteLanMisses(res.Misses)
		log.Warn().Str("using", info.LanIP).Int("sweep_misses", res.Misses).Msg("camera not found on LAN, using last known address")
		if m.onLanStatus != nil {
			m.onLanStatus(cam)
		}
		return false
	}
	cam.noteLanVerified(res.Source)
	if m.onLanStatus != nil {
		m.onLanStatus(cam)
	}
	before := info.LanIP
	if !cam.SetLanIP(res.IP) {
		log.Debug().Str("ip", res.IP).Msg("camera LAN IP verified")
		return false
	}
	after := cam.GetInfo().LanIP
	if after == cloud {
		log.Info().Str("old_ip", before).Msg("Wyze cloud caught up with the camera's LAN IP")
	} else {
		log.Info().Str("old_ip", before).Str("ip", after).Msg("camera LAN IP differs from Wyze cloud, corrected")
	}
	if m.onLanIPChange != nil {
		m.onLanIPChange(cam, before, after, res.Source)
	}
	return true
}

// EnsureLanIP returns the camera's effective LAN address and, when it
// has none yet, runs the resolver first. gwell-proxy reads the address
// once per connect; an empty answer sends it to the cloud relay, which
// stops after a few seconds of video.
func (m *Manager) EnsureLanIP(ctx context.Context, cam *Camera) string {
	if ip := cam.GetInfo().LanIP; ip != "" {
		return ip
	}
	m.resolveLanIP(ctx, cam)
	return cam.GetInfo().LanIP
}

// RecheckLanIPs asks, for every streaming TUTK camera that isn't
// delivering video at the moment, whether it still answers at the
// address go2rtc was given. go2rtc only dials when a consumer pulls
// the stream and never reports a failed dial back to us, so without
// this a camera that changed address mid-run would sit at "streaming"
// with a dead URL until the next restart. A camera that answers costs
// one ARP round trip; one that doesn't gets the full resolver ladder,
// and only a verified different address causes the stream to be
// re-registered — an unreachable camera is left alone so a battery
// camera asleep in the yard doesn't flap. A camera with live video is
// skipped outright: bytes arriving from the address prove it better
// than ARP can.
func (m *Manager) RecheckLanIPs(ctx context.Context) {
	r := m.lanResolver()
	go2rtc := m.go2rtcClient()
	if r == nil || go2rtc == nil {
		return
	}

	m.mu.RLock()
	var cams []*Camera
	for _, c := range m.cameras {
		if c.GetState() != StateStreaming || c.fixedIP() != "" {
			continue
		}
		if _, protocol := m.streamSourceFor(c); !lanDialed(protocol) {
			continue
		}
		// Video arriving from the address right now is better proof
		// than any ARP reply; a camera that's live is left alone.
		if c.Snapshot().Video == VideoLive {
			continue
		}
		cams = append(cams, c)
	}
	m.mu.RUnlock()

	var wg sync.WaitGroup
	for _, cam := range cams {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		c := cam
		safe.Go(safe.Name{"lan ip recheck", c.Name()}, func() {
			defer wg.Done()
			m.recheckLanIP(ctx, r, go2rtc, c)
		})
	}
	wg.Wait()
}

func (m *Manager) recheckLanIP(ctx context.Context, r LANResolver, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	info := cam.GetInfo()
	ok, err := r.Check(ctx, info.LanIP, info.LanMAC())
	if err != nil {
		m.log.Debug().Err(err).Str("cam", cam.Name()).Str("ip", info.LanIP).Msg("lan ip recheck skipped")
		return
	}
	if ok {
		cam.noteLanVerified("")
		return
	}
	m.log.Debug().Str("cam", cam.Name()).Str("ip", info.LanIP).Msg("camera no longer answers at its address, resolving")
	if !m.resolveLanIP(ctx, cam) {
		return
	}
	m.log.Info().
		Str("cam", cam.Name()).
		Str("old_ip", info.LanIP).
		Str("ip", cam.GetInfo().LanIP).
		Msg("LAN IP changed while streaming")
	m.reRegister(ctx, go2rtc, cam)
}
