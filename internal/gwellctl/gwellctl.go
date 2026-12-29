// Package gwellctl is the bridge's client for gwell-proxy's control
// API (/control/<cameraID>/... and the POSTs of /stream/<cameraID>/).
// gwell-proxy sends a setting over a
// short Gwell control session and replies when a read from the camera
// shows the new value.
package gwellctl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

// Client calls gwell-proxy on the loopback port.
type Client struct {
	base      string
	http      *http.Client
	waypoints wyzeapi.WaypointSource
}

// New returns a client for gwell-proxy on 127.0.0.1:port. The timeout
// is above gwell-proxy's own 90 s limit for a set. Only GoToPoint and Home
// use waypoints.
func New(port int, waypoints wyzeapi.WaypointSource) *Client {
	return &Client{
		base:      "http://127.0.0.1:" + strconv.Itoa(port),
		http:      &http.Client{Timeout: 100 * time.Second},
		waypoints: waypoints,
	}
}

// lensMode is gwell-proxy's name for a night vision mode.
func lensMode(m wyzectl.NightVisionMode) (string, error) {
	switch m {
	case wyzectl.NightVisionAuto, wyzectl.NightVisionOn, wyzectl.NightVisionOff:
		return m.String(), nil
	}
	return "", fmt.Errorf("gwellctl: bad night vision mode %d", m)
}

// Reconnect ends gwell-proxy's wait before it connects to camera mac
// again. It does nothing when the camera streams or has no viewer.
func (c *Client) Reconnect(ctx context.Context, mac string) error {
	return c.stream(ctx, mac, "reconnect")
}

// Stop ends the P2P session of camera mac when its last viewer leaves, with no
// linger.
func (c *Client) Stop(ctx context.Context, mac string) error {
	return c.stream(ctx, mac, "stop")
}

func (c *Client) stream(ctx context.Context, mac, op string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.base+"/stream/"+url.PathEscape(mac)+"/"+op, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("gwellctl: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("gwellctl: %s %s: %d", op, mac, resp.StatusCode)
	}
	return nil
}

// SetNightVision sets every lens of camera mac to mode. It returns nil
// only when the camera shows the new value.
func (c *Client) SetNightVision(ctx context.Context, mac string, lenses int, mode wyzectl.NightVisionMode) error {
	m, err := lensMode(mode)
	if err != nil {
		return err
	}
	return c.put(ctx, mac, "nightvision", map[string]any{"mode": m, "lenses": lenses})
}

// SetSetting writes the setting name on every lens of camera mac: 1 is on
// or dusk, 0 is off or dark; motion_sensitivity is 1 to 100 and
// motion_level 0 to 4. It returns nil only when the camera shows the new
// value.
func (c *Client) SetSetting(ctx context.Context, mac string, lenses int, name string, value int) error {
	return c.put(ctx, mac, "setting/"+url.PathEscape(name), map[string]any{"value": value, "lenses": lenses})
}

// Settings reads the settings of camera mac by the names of SetSetting, with
// night_vision 0 auto, 1 off and 2 on. A setting that the camera does not
// have is absent.
func (c *Client) Settings(ctx context.Context, mac string) (map[string]int, error) {
	var out map[string]int
	err := c.do(ctx, http.MethodGet, mac, "settings", nil, &out)
	return out, err
}

func (c *Client) put(ctx context.Context, mac, path string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPut, mac, path, data, nil)
}

func (c *Client) do(ctx context.Context, method, mac, path string, data []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method,
		c.base+"/control/"+url.PathEscape(mac)+"/"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("gwellctl: %w", err)
	}
	defer resp.Body.Close()
	data, _ = io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusConflict {
		return wyzectl.ErrCameraOffline
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) != nil || e.Error == "" {
			e.Error = string(data)
		}
		return fmt.Errorf("gwellctl: %s %s: %d %s", path, mac, resp.StatusCode, e.Error)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("gwellctl: %s %s: %w", path, mac, err)
		}
	}
	return nil
}

// RotateByAction turns camera mac until RotationStop. The camera has one
// speed, so speed has no effect. Only a camera that streams takes a move;
// for another one the error is wyzectl.ErrCameraOffline.
func (c *Client) RotateByAction(ctx context.Context, mac string, dir wyzectl.RotationDirection, _ uint8) error {
	return c.move(ctx, mac, dir, 0)
}

// Step turns camera mac one step of about deg degrees. The camera has 5
// step sizes to the left and right, and 3 up and down.
func (c *Client) Step(ctx context.Context, mac string, dir wyzectl.RotationDirection, deg int) error {
	sizes := 5
	if dir == wyzectl.RotationUp || dir == wyzectl.RotationDown {
		sizes = 3
	}
	return c.move(ctx, mac, dir, stepSize(deg, sizes))
}

// stepSize spreads 5 to 30 degrees over the step sizes 1 to sizes.
func stepSize(deg, sizes int) int {
	const lo, hi = 5, 30
	deg = min(max(deg, lo), hi)
	return 1 + ((deg-lo)*(sizes-1)+(hi-lo)/2)/(hi-lo)
}

func (c *Client) move(ctx context.Context, mac string, dir wyzectl.RotationDirection, step int) error {
	names := []string{
		wyzectl.RotationStop: "stop", wyzectl.RotationLeft: "left", wyzectl.RotationRight: "right",
		wyzectl.RotationUp: "up", wyzectl.RotationDown: "down",
	}
	if int(dir) >= len(names) {
		return fmt.Errorf("gwellctl: unknown direction %d", dir)
	}
	return c.ptz(ctx, mac, map[string]any{"direction": names[dir], "step": step})
}

func (c *Client) ptz(ctx context.Context, mac string, body map[string]any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, mac, "ptz", data, nil)
}

// QuickReply makes doorbell mac say its reply n, from 0. The doorbell must
// stream.
func (c *Client) QuickReply(ctx context.Context, mac string, n int) error {
	return c.do(ctx, http.MethodPost, mac, "reply", fmt.Appendf(nil, `{"index":%d}`, n), nil)
}

// GoToPoint moves camera mac to waypoint n of the Wyze app, from 1. The
// camera must stream.
func (c *Client) GoToPoint(ctx context.Context, mac string, info wyzeapi.CameraInfo, n int) error {
	p, err := c.waypoints.Point(info, n)
	if err != nil {
		return err
	}
	return c.goTo(ctx, mac, n, p)
}

// Home moves camera mac to its home waypoint; the camera must stream. With
// none saved, a model that can do it resets its position, and the others give
// wyzeapi.ErrNoWaypoint.
func (c *Client) Home(ctx context.Context, mac string, info wyzeapi.CameraInfo) error {
	n, p, err := c.waypoints.Home(info)
	switch {
	case err != nil:
		return err
	case n > 0:
		return c.goTo(ctx, mac, n, p)
	case wyzeapi.ModelSpecFor(info.Model).GwellReset:
		return c.do(ctx, http.MethodPost, mac, "resetposition", nil, nil)
	}
	return fmt.Errorf("%w: this camera needs a home waypoint", wyzeapi.ErrNoWaypoint)
}

func (c *Client) goTo(ctx context.Context, mac string, n int, p wyzeapi.Waypoint) error {
	return c.ptz(ctx, mac, map[string]any{"point": n, "x": p.Horizontal, "y": p.Vertical})
}
