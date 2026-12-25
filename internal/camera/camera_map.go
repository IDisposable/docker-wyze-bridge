package camera

import (
	"context"
	"encoding/hex"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

type mapRow struct {
	Name string  `json:"name"`
	MAC  *string `json:"mac"`
}

var mapAddress = regexp.MustCompile(`(?i)^([0-9a-f]{12}|([0-9a-f]{2}:){5}[0-9a-f]{2}|([0-9a-f]{2}-){5}[0-9a-f]{2})$`)

func stationCandidate(s string) string {
	if !mapAddress.MatchString(s) {
		return ""
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, ":", ""), "-", "")
	b, err := hex.DecodeString(s)
	if err != nil || b[0]&1 != 0 || s == "000000000000" {
		return ""
	}
	return strings.ToLower(s)
}

// Count collisions before model, user and rule filters or name suffixes.
// Keep the counts only for the duration of this discovery.
type mapInventory struct {
	names, addresses map[string]int
	malformed        bool
}

func (i *mapInventory) note(nickname, raw string, valid bool) {
	if !valid {
		i.malformed = true
		return
	}
	if i.names == nil {
		i.names = make(map[string]int)
		i.addresses = make(map[string]int)
	}
	cam := wyzeapi.CameraInfo{Nickname: nickname, MAC: raw}
	i.names[cam.NormalizedName()]++
	if mac := stationCandidate(raw); mac != "" {
		i.addresses[mac]++
	}
}

func (i *mapInventory) project(bindings []mapBinding, eligible []wyzeapi.CameraInfo) []mapRow {
	rows := make([]mapRow, len(bindings))
	for idx, b := range bindings {
		rows[idx].Name = b.Name
		for _, cam := range eligible {
			if cam.Nickname == "" || cam.Nickname != b.Nickname {
				continue
			}
			name := cam.NormalizedName()
			if name == "" || name != cam.Name || i.names[name] != 1 {
				continue
			}
			if mac := stationCandidate(cam.MAC); mac != "" && i.addresses[mac] == 1 {
				rows[idx].MAC = &mac
			}
		}
	}
	return rows
}

type mapSnapshot struct {
	generation uint64
	observed   time.Time
	rows       []mapRow
	// All successes since the last failure share a cancellation signal.
	// A coalesced wake-up must never hide a failed discovery.
	valid      context.Context
	invalidate context.CancelFunc
}

type mapState struct {
	attempt  uint64
	snapshot *mapSnapshot
}

// A single immutable slot, no device history. A slow consumer never owns
// a lock on a camera or runs on the discovery goroutine.
type mapExporter struct {
	config  mapConfig
	state   atomic.Pointer[mapState]
	changed chan struct{}
}

func (o *mapExporter) begin() *mapState {
	for {
		prev := o.state.Load()
		next := &mapState{attempt: 1}
		if prev != nil {
			next.attempt = prev.attempt + 1
			next.snapshot = prev.snapshot
		}
		if o.state.CompareAndSwap(prev, next) {
			return next
		}
	}
}

func (o *mapExporter) finish(owner *mapState, snapshot *mapSnapshot) bool {
	old := owner.snapshot
	if snapshot != nil {
		if old == nil {
			snapshot.valid, snapshot.invalidate = context.WithCancel(context.Background())
		} else {
			snapshot.valid, snapshot.invalidate = old.valid, old.invalidate
		}
	}
	// A failed refresh clears the slot. A superseded request cannot
	// resurrect it or invalidate a newer successful refresh.
	if !o.state.CompareAndSwap(owner, &mapState{attempt: owner.attempt, snapshot: snapshot}) {
		if snapshot != nil && old == nil {
			snapshot.invalidate()
		}
		return false
	}
	if snapshot == nil && old != nil {
		old.invalidate()
	}
	select {
	case o.changed <- struct{}{}:
	default:
	}
	return true
}

// A selection change also revokes in-flight discoveries that used the old rules.
// Called under the manager lock. No network or file I/O runs here.
func (m *Manager) invalidateCameraMap() {
	if o := m.cameraMap; o != nil {
		for {
			state := o.state.Load()
			if state == nil || o.finish(state, nil) {
				return
			}
		}
	}
}

func (o *mapExporter) current(now time.Time, refresh time.Duration) *mapSnapshot {
	state := o.state.Load()
	if state == nil || state.snapshot == nil || refresh <= 0 {
		return nil
	}
	if now.Before(state.snapshot.observed) || now.After(state.snapshot.expiry(refresh)) {
		// Retire expired data even if the wall clock moves back later.
		// A pending discovery owns its slot until its own completion.
		if state.attempt == state.snapshot.generation {
			o.finish(state, nil)
		}
		return nil
	}
	return state.snapshot
}

// Observation time has whole-second precision. Compare the exact age.
func (s *mapSnapshot) expiry(refresh time.Duration) time.Time {
	return s.observed.Add(refresh + 5*time.Minute)
}
