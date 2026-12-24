package camera

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
)

// The two streams of the RTSP server in Wyze's normal firmware.
const (
	rtspMainPath = "/stream0"
	rtspSDPath   = "/stream1"
)

var errRTSPURL = errors.New("not an rtsp:// or rtsps:// URL with a host")

// parseRTSPURL reads the RTSP_URL_<CAM> option. The password can have an
// "@", a "/" or a "#" as the user typed it, or percent-encoded. The error
// never has the URL in it, because the URL has the password.
func parseRTSPURL(raw string) (*url.URL, error) {
	scheme, rest, ok := strings.Cut(strings.TrimSpace(raw), "://")
	if !ok {
		return nil, errRTSPURL
	}
	switch scheme = strings.ToLower(scheme); scheme {
	case "rtsp":
	case "rtsps", "rtspx":
		// The camera's certificate is self-signed. rtspx is go2rtc's RTSPS
		// without the certificate check.
		scheme = "rtspx"
	default:
		return nil, errRTSPURL
	}
	login := ""
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		login, rest = rest[:at], rest[at+1:]
	}
	// go2rtc reads its own options after a "#".
	rest, _, _ = strings.Cut(rest, "#")
	u, err := url.Parse(scheme + "://" + rest)
	if err != nil || u.Hostname() == "" {
		return nil, errRTSPURL
	}
	if login != "" {
		user, pass, _ := strings.Cut(login, ":")
		u.User = url.UserPassword(unescaped(user), unescaped(pass))
	}
	return u, nil
}

func unescaped(s string) string {
	if v, err := url.PathUnescape(s); err == nil {
		return v
	}
	return s
}

// hasRTSPSD says whether the camera's RTSP server has an SD stream.
func hasRTSPSD(u *url.URL) bool { return u != nil && u.Path == rtspMainPath }

// rtspSource is the go2rtc source of u at quality.
func rtspSource(u *url.URL, quality string) string {
	src := *u
	if quality == "sd" && hasRTSPSD(u) {
		src.Path = rtspSDPath
	}
	// The camera has no RTSP speaker channel. Without backchannel=0 go2rtc
	// connects a second time to find that out.
	return src.String() + "#backchannel=0"
}

// setRTSPURL makes cam stream from its RTSP server. nil is off.
func (c *Camera) setRTSPURL(u *url.URL) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rtspURL = u
}

// usesRTSPLocked is false with audio off: a V3 sends no video to a client
// that does not also take the audio, so the camera uses its own route.
func (c *Camera) usesRTSPLocked() bool { return c.rtspURL != nil && !c.rtspFailed && c.AudioOn }

// UsesRTSP says whether the video comes from the camera's RTSP server.
func (c *Camera) UsesRTSP() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.usesRTSPLocked()
}

// rtspStream is the go2rtc source of the camera's RTSP server at quality,
// or "" when the camera does not use it or has no such stream.
func (c *Camera) rtspStream(quality string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.usesRTSPLocked() || quality == "sd" && !hasRTSPSD(c.rtspURL) {
		return ""
	}
	return rtspSource(c.rtspURL, quality)
}

// takesQuality says whether the bridge can select cam's HD or SD stream.
func (m *Manager) takesQuality(cam *Camera) bool {
	switch _, protocol := m.streamSourceFor(cam); protocol {
	case "tutk":
		return true
	case "rtsp":
		return cam.rtspStream("sd") != ""
	}
	return false
}

// applyRTSP reads RTSP_URL_<CAM> for a new camera.
func (m *Manager) applyRTSP(cam *Camera) {
	raw := m.cfg.CamRTSPURL(cam.Name())
	if raw == "" {
		return
	}
	u, err := parseRTSPURL(raw)
	if err != nil {
		m.log.Warn().Err(err).Str("cam", cam.Name()).Msg("RTSP_URL ignored")
		return
	}
	cam.setRTSPURL(u)
}

// rtspLoginRefused says whether msg is the camera refusing the login.
func rtspLoginRefused(msg string) bool {
	return strings.Contains(msg, "wrong user/pass") || strings.Contains(msg, "user/pass not provided")
}

// recordRTSPFailure counts a failure of cam's RTSP server. At threshold it
// moves the camera to its own route until a manual reconnect or a restart
// of the bridge, and returns true.
func (m *Manager) recordRTSPFailure(cam *Camera, now time.Time, threshold int) bool {
	if threshold <= 0 {
		return false // operator disabled auto-fallback
	}
	cam.mu.Lock()
	if !cam.usesRTSPLocked() {
		cam.mu.Unlock()
		return false
	}
	cam.tutkFailStreak++
	streak := cam.tutkFailStreak
	if streak < threshold {
		cam.mu.Unlock()
		return false
	}
	cam.rtspFailed = true
	cam.protocolChangedAt = now
	cam.tutkFailStreak = 0
	cam.mu.Unlock()
	_, _, own := cam.streamRoute()
	m.log.Warn().
		Str("cam", cam.Name()).
		Int("streak", streak).
		Str("protocol", own).
		Msg("the camera's RTSP server fails, using its own protocol")
	if m.onProtocolFallback != nil {
		m.onProtocolFallback(cam.Name(), "rtsp", own, streak)
	}
	return true
}

// leaveRefusedRTSP moves cam off its RTSP server at the first refused
// login. A refused login does not heal, and after some of them the camera
// closes every connection.
func (m *Manager) leaveRefusedRTSP(ctx context.Context, cam *Camera, now time.Time) {
	if !m.recordRTSPFailure(cam, now, 1) {
		return
	}
	go2rtc := m.go2rtcClient()
	if go2rtc == nil {
		return
	}
	m.registerStream(ctx, go2rtc, cam)
	if cam.GetState() == StateStreaming && m.onStreamRestart != nil {
		m.onStreamRestart(cam, "RTSP login refused")
	}
}

// retryRTSP lets a camera that left its RTSP server try it again.
func (m *Manager) retryRTSP(cam *Camera, now time.Time) {
	_, _, own := cam.streamRoute()
	cam.mu.Lock()
	failed := cam.rtspFailed
	if failed {
		cam.rtspFailed = false
		cam.protocolChangedAt = now
		cam.tutkFailStreak = 0
	}
	cam.mu.Unlock()
	if failed && m.onProtocolFallback != nil {
		m.onProtocolFallback(cam.Name(), own, "rtsp", 0)
	}
}

// ControlStream is the go2rtc stream that takes the TUTK commands of
// camera name: <name>_tutk while the video comes from the camera's RTSP
// server, else the camera's own stream.
func (m *Manager) ControlStream(name string) string {
	cam := m.GetCamera(name)
	if cam == nil || !cam.UsesTUTK() || !cam.UsesRTSP() {
		return name
	}
	if light := m.LightStream(name); light != "" {
		return light
	}
	return name
}
