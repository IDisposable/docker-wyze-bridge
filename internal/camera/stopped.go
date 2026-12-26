package camera

import (
	"maps"
	"slices"
)

// Stopped cameras: a stop command (WebUI, API, MQTT) holds until a start or
// a restart, also across a restart of the bridge. Keyed by MAC, and
// persisted by main.go through OnStoppedChange.

// SetSavedStopped installs the persisted MACs (startup, before the first
// Discover).
func (m *Manager) SetSavedStopped(macs []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped = make(map[string]bool, len(macs))
	for _, mac := range macs {
		if key := normalizeIgnoreMAC(mac); key != "" {
			m.stopped[key] = true
		}
	}
}

// OnStoppedChange registers the hook for the list of stopped MACs.
func (m *Manager) OnStoppedChange(fn func(macs []string)) {
	m.onStoppedChange = fn
}

// applyStoppedLocked stops a camera that enters the registry, when it was
// stopped before. Call with m.mu held.
func (m *Manager) applyStoppedLocked(cam *Camera) {
	if m.stopped[normalizeIgnoreMAC(cam.Info.MAC)] {
		cam.streams.stopped.Store(true)
		cam.streams.held.Store(true)
	}
}

// saveStopped saves whether cam's stop holds across a restart. It reads the
// flag under stoppedMu, so of two commands at the same time the last save
// has the state of the camera.
func (m *Manager) saveStopped(cam *Camera) {
	mac := normalizeIgnoreMAC(cam.GetInfo().MAC)
	if mac == "" {
		return
	}
	m.stoppedMu.Lock()
	defer m.stoppedMu.Unlock()
	stopped := cam.streams.held.Load()
	m.mu.Lock()
	if m.stopped[mac] == stopped {
		m.mu.Unlock()
		return
	}
	if stopped {
		if m.stopped == nil {
			m.stopped = make(map[string]bool)
		}
		m.stopped[mac] = true
	} else {
		delete(m.stopped, mac)
	}
	macs := slices.Sorted(maps.Keys(m.stopped))
	m.mu.Unlock()
	if m.onStoppedChange != nil {
		m.onStoppedChange(macs)
	}
}

// AutoWake says whether the bridge can start the camera's video with no
// user who asks for it: a player on the dashboard, or an interval snapshot.
// That empties the battery of a battery camera.
func (m *Manager) AutoWake(cam *Camera) bool {
	if on, ok := m.cfg.CamAutoWake(cam.Name()); ok {
		return on
	}
	return !cam.GetInfo().HasBattery()
}
