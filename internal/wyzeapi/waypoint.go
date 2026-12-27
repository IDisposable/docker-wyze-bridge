package wyzeapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Waypoint is a position saved in the Wyze app for a pan camera, in the
// units of the camera (not degrees).
type Waypoint struct {
	Horizontal int
	Vertical   int
	Home       bool
}

// ErrNoWaypoint is a waypoint that the camera's list does not have.
var ErrNoWaypoint = errors.New("waypoint not saved in the Wyze app")

// WaypointSource reads the waypoints of a camera. Client.GetWaypoints is one.
type WaypointSource func(cam CameraInfo) ([]Waypoint, error)

// Point is waypoint n of cam, from 1.
func (src WaypointSource) Point(cam CameraInfo, n int) (Waypoint, error) {
	points, err := src.list(cam)
	if err != nil {
		return Waypoint{}, err
	}
	if n < 1 || n > len(points) {
		return Waypoint{}, fmt.Errorf("%w: %d (%d saved)", ErrNoWaypoint, n, len(points))
	}
	return points[n-1], nil
}

// Home is the home waypoint of cam and its number, or 0 when none is saved.
func (src WaypointSource) Home(cam CameraInfo) (int, Waypoint, error) {
	points, err := src.list(cam)
	if err != nil {
		return 0, Waypoint{}, err
	}
	for i, p := range points {
		if p.Home {
			return i + 1, p, nil
		}
	}
	return 0, Waypoint{}, nil
}

func (src WaypointSource) list(cam CameraInfo) ([]Waypoint, error) {
	if src == nil {
		return nil, errors.New("no waypoint source")
	}
	return src(cam)
}

const waypointPath = "/v2/waypoint/get_list"

// GetWaypoints reads the waypoints of a Lake or Gwell pan camera, in the order of
// the Wyze app. It sends the phone app's request, then the signed request
// of the web app.
func (c *Client) GetWaypoints(cam CameraInfo) ([]Waypoint, error) {
	resp, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		payload := func() map[string]any {
			p := authenticatedPayload(auth, "get_property_list")
			p["nonce"] = strconv.FormatInt(time.Now().UnixMilli(), 10)
			p["device_mac"] = cam.MAC
			p["device_model"] = cam.Model
			return p
		}
		resp, err := c.postJSON(c.NewWyzeURL+waypointPath, c.defaultHeaders(), payload())
		if err == nil || isAccessTokenExpired(err) || IsBackoff(err) {
			return resp, err
		}
		c.log.Debug().Err(err).Str("cam", cam.Name).Msg("waypoint list: trying the signed request")
		signed, serr := c.lakePost(context.Background(), auth, waypointPath, lakeConnectAppInfo, payload())
		if serr != nil {
			return nil, fmt.Errorf("%w; signed request: %w", err, serr)
		}
		data, _ := signed["data"].(map[string]any)
		return data, nil
	})
	if err != nil {
		return nil, fmt.Errorf("waypoint list: %w", err)
	}
	list, _ := resp["waypoint_list"].([]any)
	return parseWaypoints(list), nil
}

// parseWaypoints takes each form of the position that ha-wyzeapi#1041
// accepts: two fields, or coordinate_point as an object or as "h,v".
func parseWaypoints(list []any) []Waypoint {
	type indexed struct {
		index int
		Waypoint
	}
	var points []indexed
	for i, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		h, v := optNumber(m["horizontal"]), optNumber(m["vertical"])
		switch p := m["coordinate_point"].(type) {
		case map[string]any:
			for _, keys := range [][2]string{{"x", "y"}, {"horizontal", "vertical"}} {
				if x, y := optNumber(p[keys[0]]), optNumber(p[keys[1]]); x != nil && y != nil {
					h, v = x, y
				}
			}
		case string:
			if x, y, ok := strings.Cut(p, ","); ok {
				h, v = optNumber(x), optNumber(y)
			}
		}
		if h == nil || v == nil {
			continue
		}
		index := i
		if n := optNumber(m["index"]); n != nil {
			index = *n
		}
		home, _ := m["is_home"].(bool)
		points = append(points, indexed{index, Waypoint{*h, *v, home}})
	}
	slices.SortStableFunc(points, func(a, b indexed) int { return a.index - b.index })
	out := make([]Waypoint, len(points))
	for i, p := range points {
		out[i] = p.Waypoint
	}
	return out
}

// optNumber reads a JSON number, or a string with one, as a whole number;
// nil when it is neither.
func optNumber(v any) *int {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case string:
		var err error
		if f, err = strconv.ParseFloat(strings.TrimSpace(n), 64); err != nil {
			return nil
		}
	default:
		return nil
	}
	if f != f || f > 1<<30 || f < -(1<<30) {
		return nil
	}
	i := int(f)
	return &i
}
