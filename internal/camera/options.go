package camera

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
)

// Saved options: the bridge's own settings for one camera, made on the
// camera's page (config.Opt*). Keyed by MAC, and persisted by main.go through
// OnOptionChange. A camera with no saved option gets the environment's.

// ErrBadOption means that the option does not exist or does not take the value.
var ErrBadOption = errors.New("unknown option or value")

// SetSavedOptions installs the persisted options (startup, before the first
// Discover).
func (m *Manager) SetSavedOptions(saved map[string]map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.options = make(map[string]map[string]string, len(saved))
	for mac, options := range saved {
		if key := normalizeIgnoreMAC(mac); key != "" {
			m.options[key] = maps.Clone(options)
		}
	}
}

// OnOptionChange registers the hook for a saved option: the camera, the
// option, and all saved options by MAC (for the state file).
func (m *Manager) OnOptionChange(fn func(cam *Camera, option string, saved map[string]map[string]string)) {
	m.onOptionChange = fn
}

// SavedOptions returns the saved options of one camera.
func (m *Manager) SavedOptions(cam *Camera) map[string]string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return maps.Clone(m.options[normalizeIgnoreMAC(cam.GetInfo().MAC)])
}

// applyOptionsLocked gives the config the saved options of a camera that
// enters the registry under name. Call with m.mu held.
func (m *Manager) applyOptionsLocked(name, mac string) {
	m.cfg.SetSavedOptions(name, m.options[normalizeIgnoreMAC(mac)])
}

// SetOption saves an option of a camera and applies it. An empty value
// deletes it.
func (m *Manager) SetOption(ctx context.Context, name, option, value string) error {
	cam := m.GetCamera(name)
	if cam == nil {
		return fmt.Errorf("camera %q not found", name)
	}
	if !config.ValidCamOption(option, value) {
		return fmt.Errorf("%w: %s = %q", ErrBadOption, option, value)
	}
	info := cam.GetInfo()
	mac := normalizeIgnoreMAC(info.MAC)
	if mac == "" {
		return errors.New("camera has no MAC")
	}

	m.optionMu.Lock()
	defer m.optionMu.Unlock()
	m.mu.Lock()
	if m.options == nil {
		m.options = make(map[string]map[string]string)
	}
	options := maps.Clone(m.options[mac])
	if options == nil {
		options = make(map[string]string)
	}
	options[option] = value
	if value == "" {
		delete(options, option)
	}
	m.options[mac] = options
	if len(options) == 0 {
		delete(m.options, mac)
	}
	m.applyOptionsLocked(name, mac)
	// The maps of the cameras are never written after this, only replaced.
	saved := maps.Clone(m.options)
	m.mu.Unlock()

	m.log.Info().Str("cam", name).Str("option", option).Str("value", value).Msg("camera option saved")
	switch option {
	case config.OptAudio:
		m.applyAudio(ctx, cam, m.cfg.CamAudio(name))
	case config.OptRecord:
		cam.SetRecord(m.cfg.CamRecord(name))
	case config.OptSubstream, config.OptSplitLenses:
		m.applyExtraStreams(ctx, cam)
	}
	if m.onOptionChange != nil {
		m.onOptionChange(cam, option, saved)
	}
	return nil
}

// applyExtraStreams adds or removes cam's substream and lens streams. The
// main stream and its viewers stay.
func (m *Manager) applyExtraStreams(ctx context.Context, cam *Camera) {
	go2rtc := m.go2rtcClient()
	if go2rtc == nil {
		return
	}
	cam.streams.mu.Lock()
	defer cam.streams.mu.Unlock()
	if cam.streams.removed || cam.streams.stopped.Load() || cam.GetState() != StateStreaming {
		return // registerStream does it when the camera connects
	}
	m.applySubstreamLocked(ctx, go2rtc, cam)
	m.applyLensesLocked(ctx, go2rtc, cam)
}
