package safe

import (
	"sort"
	"time"
)

const (
	// MaxNames bounds the names that Names keeps. A name can hold a
	// camera or an MQTT topic, so the set must not grow without limit.
	MaxNames = 64
	// PinnedNames is how many of the first names keep their place: the
	// first panics often show the cause.
	PinnedNames = 16
	// OtherName holds the counts of the names that lost their place.
	OtherName = "other"
)

// NameCount is one goroutine name's panic count.
type NameCount struct {
	Count  uint64    `json:"count"`
	LastAt time.Time `json:"last_at"`
	Pinned bool      `json:"pinned,omitempty"`
}

// Names counts panics by goroutine name in bounded space. The first
// PinnedNames names keep their place. The other places hold the names
// that panicked most recently: a new name takes the place of the name
// whose last panic is oldest, and that name's count goes to Other. The
// zero value is ready to use. Names is not safe for concurrent use.
type Names struct {
	Names map[string]NameCount `json:"names,omitempty"`
	Other uint64               `json:"other,omitempty"`
}

// Add counts n panics of name, the last at at.
func (ns *Names) Add(name string, n uint64, at time.Time) {
	if ns.Names == nil {
		ns.Names = map[string]NameCount{}
	}
	if name == OtherName {
		ns.Other += n
		return
	}
	nc, ok := ns.Names[name]
	if !ok {
		if len(ns.Names) >= MaxNames && !ns.evict() {
			ns.Other += n
			return
		}
		nc.Pinned = ns.pinned() < PinnedNames
	}
	nc.Count += n
	if at.After(nc.LastAt) {
		nc.LastAt = at
	}
	ns.Names[name] = nc
}

// evict moves the unpinned name with the oldest last panic to Other.
// It returns false when every name is pinned.
func (ns *Names) evict() bool {
	var oldest string
	var oldestAt time.Time
	found := false
	for name, nc := range ns.Names {
		if nc.Pinned {
			continue
		}
		if !found || nc.LastAt.Before(oldestAt) || (nc.LastAt.Equal(oldestAt) && name < oldest) {
			oldest, oldestAt, found = name, nc.LastAt, true
		}
	}
	if !found {
		return false
	}
	ns.Other += ns.Names[oldest].Count
	delete(ns.Names, oldest)
	return true
}

func (ns *Names) pinned() int {
	n := 0
	for _, nc := range ns.Names {
		if nc.Pinned {
			n++
		}
	}
	return n
}

// Merge adds the counts of from, oldest last panic first, so the
// recent names of from keep their place. Pinned names of from that
// get a place stay pinned only when ns still has pinned places.
func (ns *Names) Merge(from Names) {
	names := make([]string, 0, len(from.Names))
	for name := range from.Names {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := from.Names[names[i]], from.Names[names[j]]
		if a.Pinned != b.Pinned {
			return a.Pinned // pinned names first, to get the pinned places
		}
		if !a.LastAt.Equal(b.LastAt) {
			return a.LastAt.Before(b.LastAt)
		}
		return names[i] < names[j]
	})
	for _, name := range names {
		nc := from.Names[name]
		ns.Add(name, nc.Count, nc.LastAt)
	}
	if from.Other > 0 {
		ns.Add(OtherName, from.Other, time.Time{})
	}
}

// Clone returns a copy that shares no map with ns.
func (ns Names) Clone() Names {
	out := Names{Other: ns.Other}
	if ns.Names != nil {
		out.Names = make(map[string]NameCount, len(ns.Names))
		for k, v := range ns.Names {
			out.Names[k] = v
		}
	}
	return out
}

// Counts returns the count of each name, with Other under OtherName
// when it is not zero.
func (ns Names) Counts() map[string]uint64 {
	out := make(map[string]uint64, len(ns.Names)+1)
	for name, nc := range ns.Names {
		out[name] = nc.Count
	}
	if ns.Other > 0 {
		out[OtherName] = ns.Other
	}
	return out
}
