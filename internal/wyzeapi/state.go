package wyzeapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// StateFile holds persisted auth and camera state. Save() is safe
// for concurrent callers (writeMu) and writes atomically via
// write-to-temp + rename.
type StateFile struct {
	Auth    *AuthState            `json:"auth,omitempty"`
	Cameras map[string]CameraInfo `json:"cameras"` // keyed by MAC
	// Ignored is the operator's WebUI ignore list. Lives here rather
	// than in config because it's edited at runtime and must survive
	// restarts without a redeploy. See camera.Manager.Ignore.
	Ignored []IgnoredCamera `json:"ignored,omitempty"`
	// Layout is the dashboard's tile order and lock, edited from the
	// WebUI and kept here so every browser sees the same arrangement.
	Layout *Layout `json:"layout,omitempty"`
	// PinnedIPs are operator-set LAN addresses keyed by MAC, for TUTK
	// cameras the resolver can't reach (another VLAN, say). A pin wins
	// over both the cloud's address and the resolver's.
	PinnedIPs map[string]string `json:"pinned_ips,omitempty"`
	// Qualities are the operator's saved HD/SD choices keyed by MAC
	// (Settings page, detail page, MQTT). A camera without one gets
	// QUALITY_<CAM> or QUALITY.
	Qualities map[string]string `json:"qualities,omitempty"`
	// CameraOptions are the options saved on the camera pages, keyed by MAC
	// and then by option. See camera.Manager.SetOption.
	CameraOptions map[string]map[string]string `json:"camera_options,omitempty"`
	// Stopped are the MACs of the cameras that the user stopped.
	Stopped []string `json:"stopped,omitempty"`
	// Rules are the WebUI's runtime camera rules (network scope, name /
	// MAC / model lists), applied after the env filters on every
	// discovery. See camera.Manager.SetRules.
	Rules *CameraRules `json:"rules,omitempty"`
	// HAStreamCameras maps MAC to the HA Generic Camera config entry
	// the bridge made for it (HA_STREAM_CAMERAS).
	HAStreamCameras map[string]string `json:"ha_stream_cameras,omitempty"`
	// ONVIFPorts maps the MAC of an ONVIF device to the port the bridge
	// gave it (ONVIF_CAMERA_PORTS).
	ONVIFPorts map[string]int `json:"onvif_ports,omitempty"`
	Updated    time.Time      `json:"updated"`

	writeMu sync.Mutex
}

// Layout is the operator's dashboard arrangement: camera names in
// display order (cameras not listed follow, by name), whether the
// tiles are locked against dragging, and a per-camera view rotation
// in degrees (0, 90, 180, 270) for cameras mounted sideways or upside
// down. Rotation only turns the picture in the WebUI; the stream the
// camera sends is untouched.
type Layout struct {
	Order    []string       `json:"order"`
	Locked   bool           `json:"locked"`
	Rotation map[string]int `json:"rotation,omitempty"`
}

// SetLayout replaces the layout under the same lock Save uses.
func (sf *StateFile) SetLayout(l Layout) {
	sf.writeMu.Lock()
	cp := Layout{Order: append([]string(nil), l.Order...), Locked: l.Locked}
	if len(l.Rotation) > 0 {
		cp.Rotation = make(map[string]int, len(l.Rotation))
		maps.Copy(cp.Rotation, l.Rotation)
	}
	sf.Layout = &cp
	sf.writeMu.Unlock()
}

// CameraRules is what the Settings page edits. Scope "local" keeps only
// cameras whose cloud-reported IP sits on one of the bridge's subnets
// (or on an extra CIDR listed in Subnets); "" or "any" keeps every
// camera. Names are nickname patterns with * as a wildcard, MACs and
// Models exact (case-insensitive; a model may be the code or the
// display name). With Block the listed cameras are dropped; without
// it, and with any list non-empty, only the listed cameras are kept.
type CameraRules struct {
	Scope   string   `json:"scope,omitempty"`
	Subnets []string `json:"subnets,omitempty"`
	Names   []string `json:"names,omitempty"`
	MACs    []string `json:"macs,omitempty"`
	Models  []string `json:"models,omitempty"`
	Block   bool     `json:"block"`
}

// Empty reports whether the rules do nothing at all.
func (r CameraRules) Empty() bool {
	return (r.Scope == "" || r.Scope == "any") && len(r.Names) == 0 && len(r.MACs) == 0 && len(r.Models) == 0
}

// SetRules replaces the rules under the same lock Save uses. Empty
// rules clear the field from the file.
func (sf *StateFile) SetRules(r CameraRules) {
	sf.writeMu.Lock()
	if r.Empty() && len(r.Subnets) == 0 {
		sf.Rules = nil
	} else {
		cp := r
		cp.Subnets = append([]string(nil), r.Subnets...)
		cp.Names = append([]string(nil), r.Names...)
		cp.MACs = append([]string(nil), r.MACs...)
		cp.Models = append([]string(nil), r.Models...)
		sf.Rules = &cp
	}
	sf.writeMu.Unlock()
}

// SetPinnedIPs replaces the pinned addresses under the same lock Save
// uses. An empty map clears the field from the file.
func (sf *StateFile) SetPinnedIPs(pins map[string]string) {
	sf.writeMu.Lock()
	if len(pins) == 0 {
		sf.PinnedIPs = nil
	} else {
		sf.PinnedIPs = make(map[string]string, len(pins))
		maps.Copy(sf.PinnedIPs, pins)
	}
	sf.writeMu.Unlock()
}

// SetQualities replaces the saved quality choices under the same lock
// Save uses. An empty map clears the field from the file.
func (sf *StateFile) SetQualities(saved map[string]string) {
	sf.writeMu.Lock()
	if len(saved) == 0 {
		sf.Qualities = nil
	} else {
		sf.Qualities = make(map[string]string, len(saved))
		maps.Copy(sf.Qualities, saved)
	}
	sf.writeMu.Unlock()
}

// SetCameraOptions replaces the saved options under the same lock Save uses.
// The caller does not write to the maps after the call.
func (sf *StateFile) SetCameraOptions(saved map[string]map[string]string) {
	sf.writeMu.Lock()
	sf.CameraOptions = saved
	sf.writeMu.Unlock()
}

// SetStopped replaces the list of stopped cameras under the same lock Save
// uses.
func (sf *StateFile) SetStopped(macs []string) {
	sf.writeMu.Lock()
	sf.Stopped = slices.Clone(macs)
	sf.writeMu.Unlock()
}

// SetHAStreamCameras replaces the MAC to config entry map under the
// same lock Save uses. An empty map clears the field from the file.
func (sf *StateFile) SetHAStreamCameras(entries map[string]string) {
	sf.writeMu.Lock()
	if len(entries) == 0 {
		sf.HAStreamCameras = nil
	} else {
		sf.HAStreamCameras = maps.Clone(entries)
	}
	sf.writeMu.Unlock()
}

// SetONVIFPorts replaces the MAC to ONVIF port map under the same lock
// Save uses.
func (sf *StateFile) SetONVIFPorts(ports map[string]int) {
	sf.writeMu.Lock()
	sf.ONVIFPorts = maps.Clone(ports)
	sf.writeMu.Unlock()
}

// IgnoredCamera is a camera the operator told the bridge to leave
// alone. Keyed by MAC because nicknames change; the nickname and model
// are carried only so the ignored list in the WebUI reads well.
type IgnoredCamera struct {
	MAC      string    `json:"mac"`
	Nickname string    `json:"nickname,omitempty"`
	Model    string    `json:"model,omitempty"`
	Since    time.Time `json:"since"`
}

// SetIgnored replaces the ignore list under the same lock Save uses,
// so a save racing the edit never marshals a half-written slice.
func (sf *StateFile) SetIgnored(list []IgnoredCamera) {
	sf.writeMu.Lock()
	sf.Ignored = append([]IgnoredCamera(nil), list...)
	sf.writeMu.Unlock()
}

// LoadState reads the state file from disk.
func LoadState(stateDir string, log zerolog.Logger) (*StateFile, error) {
	path := filepath.Join(stateDir, "wyze-bridge.state.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		log.Debug().Msg("no state file found, starting fresh")
		return &StateFile{Cameras: make(map[string]CameraInfo)}, nil
	}
	if err != nil {
		return nil, err
	}

	var sf StateFile
	if err := json.Unmarshal(data, &sf); err != nil {
		log.Warn().Err(err).Msg("corrupt state file, starting fresh")
		return &StateFile{Cameras: make(map[string]CameraInfo)}, nil
	}

	if sf.Cameras == nil {
		sf.Cameras = make(map[string]CameraInfo)
	}

	log.Info().
		Time("updated", sf.Updated).
		Int("cameras", len(sf.Cameras)).
		Bool("has_auth", sf.Auth != nil).
		Msg("state file loaded")

	return &sf, nil
}

// Save writes the state file to disk atomically.
func (sf *StateFile) Save(stateDir string) error {
	sf.writeMu.Lock()
	defer sf.writeMu.Unlock()

	sf.Updated = time.Now()
	data, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(stateDir, "wyze-bridge.state.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("write tmp state file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename tmp state file: %w", err)
	}
	return nil
}

// UpdateCameras replaces the camera list in the state file.
func (sf *StateFile) UpdateCameras(cameras []CameraInfo) {
	sf.Cameras = make(map[string]CameraInfo, len(cameras))
	for _, cam := range cameras {
		sf.Cameras[cam.MAC] = cam
	}
}
