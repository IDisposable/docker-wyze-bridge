package hacore

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// StreamCameras gives each bridged camera a Generic Camera entry in
// HA with the camera's RTSP stream, so HA can play it live. The MQTT
// camera entity has images only. An entry is made once per MAC and
// never deleted here; the map from MAC to entry ID is persisted with
// the save callback.
type StreamCameras struct {
	client   *Client
	log      zerolog.Logger
	rtspBase *url.URL // rtsp://[user:pass@]host:port/
	save     func(map[string]string)

	mu      sync.Mutex
	entries map[string]string // MAC -> config entry ID
	busy    map[string]bool
	retry   map[string]time.Time
	labeled map[string]bool // device name and area checked this run
}

// retryWait is how long a camera waits after a failed attempt.
const retryWait = 10 * time.Minute

// NewStreamCameras returns a manager. entries is the persisted map.
func NewStreamCameras(client *Client, rtspBase *url.URL, entries map[string]string, save func(map[string]string), log zerolog.Logger) *StreamCameras {
	m := &StreamCameras{
		client:   client,
		log:      log,
		rtspBase: rtspBase,
		save:     save,
		entries:  make(map[string]string, len(entries)),
		busy:     make(map[string]bool),
		retry:    make(map[string]time.Time),
		labeled:  make(map[string]bool),
	}
	maps.Copy(m.entries, entries)
	return m
}

// EntryID returns the config entry made for mac, or "".
func (m *StreamCameras) EntryID(mac string) string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries[mac]
}

// Camera is what Ensure needs to know about one camera.
type Camera struct {
	MAC, Name, Nickname string
	// Suffix follows the device name, for one lens of a camera.
	Suffix string
	// EntityID is the ID to give the new camera entity.
	EntityID string
	// Source is the unique_id of the MQTT camera entity. The generic
	// camera takes the name and area of its device.
	Source string
}

// nameSuffix follows the source device's name in the generic camera's
// entry title and device name.
const nameSuffix = " (generic)"

// Ensure makes the Generic Camera entry for cam if HA has none. Call it
// when the camera streams: HA's config flow tests the stream. Calls for
// a camera that is in progress, or that failed in the last retryWait,
// return at once.
func (m *StreamCameras) Ensure(ctx context.Context, cam Camera) {
	m.mu.Lock()
	if m.busy[cam.MAC] || time.Now().Before(m.retry[cam.MAC]) {
		m.mu.Unlock()
		return
	}
	m.busy[cam.MAC] = true
	known := m.entries[cam.MAC]
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.busy, cam.MAC)
		m.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	log := m.log.With().Str("cam", cam.Name).Logger()

	if known != "" {
		ok, err := m.entryExists(ctx, known)
		if err != nil {
			log.Warn().Err(err).Msg("HA stream camera: cannot read config entries")
			m.failed(cam.MAC)
			return
		}
		if ok {
			m.setupOnce(ctx, cam, known, false, log)
			return
		}
		log.Info().Str("entry", known).Msg("HA stream camera entry is gone; making it again")
	}

	entryID, err := m.create(ctx, cam)
	if err != nil {
		log.Warn().Err(err).Msg("HA stream camera not made; will try again")
		m.failed(cam.MAC)
		return
	}
	m.mu.Lock()
	m.entries[cam.MAC] = entryID
	snapshot := maps.Clone(m.entries)
	m.mu.Unlock()
	if m.save != nil {
		m.save(snapshot)
	}
	m.setupOnce(ctx, cam, entryID, true, log)
}

// setupOnce runs setup for a new entry, and for a known entry once per
// run until it works.
func (m *StreamCameras) setupOnce(ctx context.Context, cam Camera, entryID string, created bool, log zerolog.Logger) {
	m.mu.Lock()
	done := m.labeled[cam.MAC]
	m.mu.Unlock()
	if done && !created {
		return
	}
	entityID, err := m.setup(ctx, cam, entryID, created)
	if err != nil {
		log.Warn().Err(err).Str("entry", entryID).Msg("HA stream camera not named")
		return
	}
	m.mu.Lock()
	m.labeled[cam.MAC] = true
	m.mu.Unlock()
	if created {
		log.Info().Str("entry", entryID).Str("entity", entityID).Msg("HA stream camera made")
	}
}

// setup gives the generic camera the name and area of the MQTT camera's
// device. HA names the entry and device from the stream host. For a new
// entry it also sets the entry title and the entity ID; the entity has
// no name of its own, so it shows the device name. A device name or
// area the user set is kept. The generic camera's unique_id is its
// entry ID.
func (m *StreamCameras) setup(ctx context.Context, cam Camera, entryID string, created bool) (string, error) {
	s, err := m.client.Open(ctx)
	if err != nil {
		return "", err
	}
	defer s.Close()
	reg, err := s.EntityRegistry(ctx)
	if err != nil {
		return "", err
	}
	var gen, src *RegistryEntry
	for i, e := range reg {
		switch {
		case e.Platform == "generic" && e.UniqueID == entryID:
			gen = &reg[i]
		case e.Platform == "mqtt" && cam.Source != "" && e.UniqueID == cam.Source:
			src = &reg[i]
		}
	}
	if gen == nil {
		return "", fmt.Errorf("no generic entity with unique_id %s", entryID)
	}
	devs, err := s.DeviceRegistry(ctx)
	if err != nil {
		return "", err
	}
	var dev, srcDev *Device
	for i, d := range devs {
		if d.ID == gen.DeviceID {
			dev = &devs[i]
		}
		if src != nil && src.DeviceID != "" && d.ID == src.DeviceID {
			srcDev = &devs[i]
		}
	}

	name := strings.TrimSpace(cam.Nickname)
	if srcDev != nil {
		name = cmp.Or(srcDev.NameByUser, srcDev.Name, name)
	}
	name = cmp.Or(name, cam.Name) + cam.Suffix + nameSuffix
	var area string
	if src != nil {
		area = src.AreaID
	}
	if area == "" && srcDev != nil {
		area = srcDev.AreaID
	}

	entityID := gen.EntityID
	if created {
		if err := s.SetEntryTitle(ctx, entryID, name); err != nil {
			return entityID, err
		}
		if err := s.UpdateEntity(ctx, gen.EntityID, cam.EntityID, ""); err != nil {
			return entityID, err
		}
		entityID = cam.EntityID
	}

	if dev == nil {
		return entityID, fmt.Errorf("no device for generic entity %s", gen.EntityID)
	}
	if dev.NameByUser != "" {
		name = ""
	}
	if dev.AreaID != "" {
		area = ""
	}
	if name == "" && area == "" {
		return entityID, nil
	}
	return entityID, s.UpdateDevice(ctx, dev.ID, name, area)
}

func (m *StreamCameras) failed(mac string) {
	m.mu.Lock()
	m.retry[mac] = time.Now().Add(retryWait)
	m.mu.Unlock()
}

func (m *StreamCameras) entryExists(ctx context.Context, entryID string) (bool, error) {
	s, err := m.client.Open(ctx)
	if err != nil {
		return false, err
	}
	defer s.Close()
	ids, err := s.ConfigEntryIDs(ctx, "generic")
	if err != nil {
		return false, err
	}
	return ids[entryID], nil
}

// StreamURL is the RTSP URL HA gets for a camera.
func (m *StreamCameras) StreamURL(camName string) string {
	u := *m.rtspBase
	u.Path = "/" + camName
	return u.String()
}

// create runs the Generic Camera config flow: the user step with the
// stream only (HA takes stills from the stream), then the preview
// confirm step.
func (m *StreamCameras) create(ctx context.Context, cam Camera) (string, error) {
	r, err := m.client.StartFlow(ctx, "generic")
	if err != nil {
		return "", err
	}
	flowID := r.FlowID
	done := false
	defer func() {
		if !done && flowID != "" {
			_ = m.client.AbortFlow(context.WithoutCancel(ctx), flowID)
		}
	}()
	if r.Type != "form" || r.StepID != "user" {
		return "", fmt.Errorf("%w: start gave %s/%s %s", ErrFlow, r.Type, r.StepID, r.Reason)
	}
	r, err = m.client.FlowStep(ctx, flowID, map[string]any{
		"stream_source": m.StreamURL(cam.Name),
		"advanced": map[string]any{
			"framerate":      2,
			"verify_ssl":     false,
			"rtsp_transport": "tcp",
		},
	})
	if err != nil {
		return "", err
	}
	if r.Type != "form" || r.StepID != "user_confirm" {
		return "", fmt.Errorf("%w: user step gave %s/%s %v", ErrFlow, r.Type, r.StepID, r.Errors)
	}
	r, err = m.client.FlowStep(ctx, flowID, map[string]any{"confirmed_ok": true})
	if err != nil {
		return "", err
	}
	if r.Type != "create_entry" {
		return "", fmt.Errorf("%w: confirm gave %s/%s %v", ErrFlow, r.Type, r.StepID, r.Errors)
	}
	done = true
	id := r.EntryID()
	if id == "" {
		return "", fmt.Errorf("%w: no entry_id in the result", ErrFlow)
	}
	return id, nil
}
