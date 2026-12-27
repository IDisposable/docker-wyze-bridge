package wyzeapi

import (
	"cmp"
	"errors"
	"slices"
	"sync"
	"time"
)

// deviceProp is one property of a group on the devicemgmt service.
type deviceProp struct{ group, prop string }

const (
	// readSplitMax is the most requests that one readProps sends.
	readSplitMax = 12
	// readSplitPause is the time with no split reads after Wyze refused
	// each part: the property is then not the cause.
	readSplitPause = time.Hour
)

// refusedProps are the properties that Wyze refused on a camera, by MAC.
type refusedProps struct {
	mu     sync.Mutex
	props  map[string]map[deviceProp]bool
	paused map[string]time.Time
}

func (r *refusedProps) keep(mac string, props []deviceProp) (left []deviceProp, split bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range props {
		if !r.props[mac][p] {
			left = append(left, p)
		}
	}
	return left, time.Now().After(r.paused[mac])
}

func (r *refusedProps) add(mac string, props []deviceProp) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.props == nil {
		r.props = map[string]map[deviceProp]bool{}
	}
	if r.props[mac] == nil {
		r.props[mac] = map[deviceProp]bool{}
	}
	for _, p := range props {
		r.props[mac][p] = true
	}
}

func (r *refusedProps) pause(mac string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paused == nil {
		r.paused = map[string]time.Time{}
	}
	r.paused[mac] = time.Now().Add(readSplitPause)
}

// readProps reads props in one request. Wyze can refuse the whole request
// for one property that the camera does not have. readProps then reads the
// halves, and does not ask this camera again for a property that Wyze
// refused by itself. A property with no value is absent. iids are the ids of
// the groups that the request sends with one.
func (c *Client) readProps(cam CameraInfo, props []deviceProp, iids map[string]int) (map[deviceProp]any, error) {
	props, split := c.refused.keep(cam.MAC, props)
	slices.SortFunc(props, func(a, b deviceProp) int {
		return cmp.Or(cmp.Compare(a.group, b.group), cmp.Compare(a.prop, b.prop))
	})
	out := map[deviceProp]any{}
	var (
		bad      []deviceProp
		refusal  error
		answered bool
		requests int
	)
	var read func(part []deviceProp) error
	read = func(part []deviceProp) error {
		if len(part) == 0 || requests == readSplitMax {
			return nil
		}
		requests++
		got, err := c.deviceMgmtGet(cam, propGroups(part, iids))
		if err == nil {
			answered = true
			for _, p := range part {
				if v := got[p.group][p.prop]; v != nil {
					out[p] = v
				}
			}
			return nil
		}
		if _, ok := errors.AsType[*WyzeAPIError](err); !ok || isAccessTokenExpired(err) || IsBackoff(err) || !split {
			return err
		}
		refusal = err
		if len(part) == 1 {
			bad = append(bad, part[0])
			return nil
		}
		half := len(part) / 2
		if err := read(part[:half]); err != nil {
			return err
		}
		return read(part[half:])
	}
	if err := read(props); err != nil {
		return nil, err
	}
	switch {
	case refusal == nil:
		return out, nil
	case !answered:
		c.refused.pause(cam.MAC)
		return nil, refusal
	}
	c.refused.add(cam.MAC, bad)
	for _, p := range bad {
		c.log.Debug().Str("cam", cam.Name).Str("property", p.group+"::"+p.prop).
			Msg("Wyze refuses this property for the camera; not read again")
	}
	return out, nil
}

// propGroups turns sorted props into the groups of a request.
func propGroups(props []deviceProp, iids map[string]int) []any {
	var groups []any
	for i := 0; i < len(props); {
		name := props[i].group
		var names []string
		for ; i < len(props) && props[i].group == name; i++ {
			names = append(names, props[i].prop)
		}
		group := map[string]any{"name": name, "properties": names}
		if iid, ok := iids[name]; ok {
			group["iid"] = iid
		}
		groups = append(groups, group)
	}
	return groups
}
