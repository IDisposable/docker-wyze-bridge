package webui

import (
	"cmp"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// ingressBasePath returns the HA ingress path prefix from the
// X-Ingress-Path header, or "" when running standalone. The returned
// value never has a trailing slash so it can be prepended directly to
// absolute paths: basePath + "/static/app.js".
func ingressBasePath(r *http.Request) string {
	p := r.Header.Get("X-Ingress-Path")
	return strings.TrimRight(p, "/")
}

// displayHost picks the hostname used to build stream URLs shown to the user.
// We prefer r.Host (whatever the browser is currently connected to) so the
// copy-to-clipboard URLs route back the same way. BRIDGE_IP is only a
// fallback — its real job is being advertised as a WebRTC ICE candidate,
// not driving UI links. Without this, browsing at localhost (WSL2 dev)
// showed a LAN IP that wasn't reachable from the host.
func (s *Server) displayHost(r *http.Request) string {
	h := r.Host
	if idx := strings.Index(h, ":"); idx >= 0 {
		h = h[:idx]
	}
	if h != "" {
		return h
	}
	return s.cfg.BridgeIP
}

// lensStyle tells style.css where the full picture is cut for the lens.
func lensStyle(l camera.Lens) template.CSS {
	return template.CSS(fmt.Sprintf("--top:%d;--bottom:%d", l.Heights[0], l.Heights[1]))
}

// renderIndex renders the camera grid page.
func (s *Server) renderIndex(w http.ResponseWriter, r *http.Request) {
	layout := s.Layout()
	bridgeIP := s.displayHost(r)
	basePath := ingressBasePath(r)

	type camData struct {
		Name        string
		Tile        string // layout key: the stream of the picture
		Lens        int    // the tile shows one lens; 0 is the full picture
		LensStyle   template.CSS
		Nickname    string
		Model       string
		ModelName   string
		State       string
		StateClass  string // State, plus "degraded" when no video is arriving (see stateClass)
		Video       string // live | idle | no_video | unknown (see camera.Video)
		VideoTitle  string // tooltip: last error / last video time
		LanAbsent   bool   // enough LAN sweeps missed it to suggest ignoring it
		LanMisses   int    // how many, for the hint's text
		Rotation    int    // view rotation in degrees from the layout
		Quality     string
		IP          string
		Recording   bool
		RTSPURL     template.URL // rtsp:// — marked safe so html/template doesn't replace with ZgotmplZ
		HLSURL      string
		WebRTCURL   string
		SnapshotURL string
		Manual      bool // play only when the user asks for it
		Go2RTCURL   string
		HEVC        bool   // the stream is H.265, which not all browsers play
		H264URL     string // the substream's Go2RTCURL for such a browser, or empty
		Curve       string // the data-curve of the player, or empty
		Straighten  bool   // the player shows the picture flat
	}

	var cams []camData
	liveCount, noVideoCount := 0, 0
	for _, t := range s.tiles(layout.Order) {
		cam := t.cam
		name := cam.Name()
		recording := false
		if s.recMgr != nil {
			recording = s.recMgr.IsRecording(name)
		}
		snap := cam.Snapshot()
		nickname := snap.Info.Nickname
		if t.lens.Number > 0 {
			nickname = t.lens.Nickname
		}
		switch snap.Video {
		case camera.VideoLive:
			liveCount++
		case camera.VideoNoVideo:
			noVideoCount++
		}
		curve, straighten := s.curveOf(cam)
		cams = append(cams, camData{
			Curve:      curve,
			Straighten: straighten,
			Name:       name,
			Tile:       t.key,
			Lens:       t.lens.Number,
			LensStyle:  lensStyle(t.lens),
			Nickname:   nickname,
			Model:      snap.Info.Model,
			ModelName:  snap.Info.ModelName(),
			State:      snap.State.String(),
			StateClass: stateClass(snap),
			Video:      snap.Video.String(),
			VideoTitle: videoTitle(snap),
			LanAbsent:  snap.LanAbsent && snap.Video != camera.VideoLive,
			LanMisses:  snap.LanMisses,
			Rotation:   layout.Rotation[t.key],
			Quality:    snap.Quality,
			IP:         snap.Info.LanIP,
			Recording:  recording,
			RTSPURL:    template.URL(fmt.Sprintf("rtsp://%s:%d/%s", bridgeIP, s.cfg.Go2RTCRTSPPort, t.key)),
			// Absolute URL through our bridge so it's usable when copied into
			// an external HLS player. Relative paths work in-browser too but
			// break when pasted elsewhere.
			HLSURL:    fmt.Sprintf("http://%s:%d/hls/%s.m3u8", bridgeIP, s.cfg.BridgePort, t.key),
			WebRTCURL: fmt.Sprintf("http://%s:%d/api/webrtc?src=%s", bridgeIP, s.cfg.Go2RTCAPIPort, t.key),
			// The tile of a lens plays the camera's stream and shows a part
			// of it, so the dashboard needs no transcode.
			SnapshotURL: fmt.Sprintf("%s/api/snapshot/%s", basePath, name),
			Manual:      !s.camMgr.AutoWake(cam),
			Go2RTCURL:   fmt.Sprintf("%s/ws?src=%s", basePath, name),
			HEVC:        snap.Info.SendsHEVC(),
			H264URL:     s.h264URL(snap.Info, name, basePath),
		})
	}

	tmpl, err := template.New("index").Funcs(templateFuncs).Parse(indexHTML)
	if err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
		s.log.Error().Err(err).Msg("index template parse error")
		return
	}

	// Ignored cameras get their own strip under the grid so an
	// accidental click is one "Restore" away from undone.
	type ignoredData struct {
		MAC      string
		Nickname string
		Model    string
		Since    string
	}
	var ignored []ignoredData
	for _, ic := range s.camMgr.Ignored() {
		nick := ic.Nickname
		if nick == "" {
			nick = ic.MAC
		}
		ignored = append(ignored, ignoredData{
			MAC:      ic.MAC,
			Nickname: nick,
			Model:    wyzeapi.CameraInfo{Model: ic.Model}.ModelName(),
			Since:    ic.Since.Local().Format("2006-01-02 15:04"),
		})
	}

	data := map[string]any{
		"Version":  s.version,
		"Cameras":  cams,
		"Ignored":  ignored,
		"Excluded": excludedRows(s.camMgr.Excluded()),
		"Locked":   layout.Locked,
		"Live":     liveCount,
		"NoVideo":  noVideoCount,
		"Uptime":   int(time.Since(s.startTime).Seconds()),
		"BasePath": basePath,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.Execute(w, data); err != nil {
		s.log.Error().Err(err).Msg("index template execute error")
	}
}

// curveOf gives the data-curve attribute of the camera's players, empty for a
// camera with no lens correction, and whether the correction is on.
func (s *Server) curveOf(cam *camera.Camera) (curve string, on bool) {
	k, on := s.camMgr.Straighten(cam)
	if k == [2]float64{} {
		return "", false
	}
	return fmt.Sprintf("%g,%g", k[0], k[1]), on
}

// h264URL is the player URL of an H.264 substream of a camera whose own
// stream is H.265 (Lake), or empty. In external go2rtc mode that substream is
// a copy, so it is H.265 too.
func (s *Server) h264URL(info wyzeapi.CameraInfo, name, basePath string) string {
	if !info.SendsHEVC() || s.cfg.Go2RTCURL != "" || !s.camMgr.HasSubstream(name) {
		return ""
	}
	return fmt.Sprintf("%s/ws?src=%s%s", basePath, name, go2rtcmgr.SubstreamSuffix)
}

// batteryLabel is the battery level for the camera page, or empty for a
// camera with no battery.
func batteryLabel(info wyzeapi.CameraInfo) string {
	switch {
	case !info.HasBattery():
		return ""
	case info.Battery == nil:
		return "not reported"
	case info.Charging != nil && *info.Charging:
		return fmt.Sprintf("%d%%, charging", *info.Battery)
	default:
		return fmt.Sprintf("%d%%", *info.Battery)
	}
}

// cardLabel is the microSD card for the camera page; "" is not reported.
func cardLabel(info wyzeapi.CameraInfo) string {
	if info.SDCardUsed != nil {
		return fmt.Sprintf("%s, %d%% used", info.SDCard, *info.SDCardUsed)
	}
	return info.SDCard
}

// renderCamera renders the single camera detail page.
func (s *Server) renderCamera(w http.ResponseWriter, r *http.Request, cam *camera.Camera) {
	bridgeIP := s.displayHost(r)
	name := cam.Name()
	basePath := ingressBasePath(r)
	recording := false
	if s.recMgr != nil {
		recording = s.recMgr.IsRecording(name)
	}
	snap := cam.Snapshot()
	cloudIP, _ := cam.LanIPs()
	paths := s.settingPaths(cam, snap)
	lenses := s.camMgr.Lenses(cam)
	lens, rotation := 0, s.rotationFor(name)
	var style template.CSS
	var lensURLs []template.URL
	for _, l := range lenses {
		lensURLs = append(lensURLs, template.URL(fmt.Sprintf("rtsp://%s:%d/%s", bridgeIP, s.cfg.Go2RTCRTSPPort, l.Stream)))
		if r.URL.Query().Get("lens") == strconv.Itoa(l.Number) {
			lens, rotation = l.Number, s.rotationFor(l.Stream)
			style = lensStyle(l)
		}
	}
	curve, straighten := s.curveOf(cam)
	data := map[string]any{
		"Curve":        curve,
		"Straighten":   straighten,
		"TakesQuality": s.camMgr.TakesQuality(cam),
		"Version":      s.version,
		"BasePath":     basePath,
		"Name":         name,
		"Nickname":     snap.Info.Nickname,
		"Model":        snap.Info.Model,
		"ModelName":    snap.Info.ModelName(),
		"State":        snap.State.String(),
		"StateClass":   stateClass(snap),
		"Video":        snap.Video.String(),
		"VideoTitle":   videoTitle(snap),
		"Rotation":     rotation,
		"Lenses":       lenses,
		"Lens":         lens,
		"LensStyle":    style,
		"LensURLs":     lensURLs,
		"LastVideo":    formatWhen(snap.LastVideo),
		"LastError":    formatError(snap),
		"Quality":      snap.Quality,
		"Audio":        snap.AudioOn,
		"Recording":    recording,
		"IP":           snap.Info.LanIP,
		"MAC":          snap.Info.MAC,
		"FWVersion":    snap.Info.FWVersion,
		"RTSPURL":      template.URL(fmt.Sprintf("rtsp://%s:%d/%s", bridgeIP, s.cfg.Go2RTCRTSPPort, name)),
		"HLSURL":       fmt.Sprintf("http://%s:%d/hls/%s.m3u8", bridgeIP, s.cfg.BridgePort, name),
		"RTSPSubURL":   rtspSubURL(s.camMgr.HasSubstream(name), bridgeIP, s.cfg.Go2RTCRTSPPort, name),
		"ONVIFURLs":    s.onvifURLs(bridgeIP, cam),
		"Go2RTCURL":    fmt.Sprintf("%s/ws?src=%s", basePath, name),
		"HEVC":         snap.Info.SendsHEVC(),
		"H264URL":      s.h264URL(snap.Info, name, basePath),
		"Battery":      batteryLabel(snap.Info),
		"SDCard":       cardLabel(snap.Info),
		"BridgeIP":     bridgeIP,
		// Network box: how the LAN resolver found (or didn't find) the
		// camera. Only TUTK cameras are dialed on the LAN; the others
		// stream through Wyze's servers or the gwell sidecar.
		"LanDialed":   lanDialedProtocol(protocolOf(snap)),
		"CloudIP":     cloudIP,
		"LanSource":   LanSourceLabel(snap.LanSource),
		"LanVerified": formatWhen(snap.LanVerifiedAt),
		"LanMisses":   snap.LanMisses,
		"LanResolver": s.lanResolverLabel(),
		"PinnedIP":    snap.PinnedIP,
		// Voice messages use the TUTK backchannel of the embedded go2rtc.
		"Speak": protocolFor(snap.Info, snap.ForceWebRTC) == "tutk" && s.cfg.Go2RTCURL == "",
		// Photo is a TUTK command only.
		"TUTKSettings": protocolFor(snap.Info, snap.ForceWebRTC) == "tutk",
		"Readback":     paths.TUTK || s.gwellSettings(snap.Info) != nil || s.cloudSettings(snap.Info) != nil,
		"Tabs":         append(s.settingsTabs(snap, paths), settingsTab{Name: "Bridge", Bridge: s.bridgeOptions(cam, snap)}),
		"Power":        s.cloud != nil,
		"PowerState":   snap.Info.Power,
	}

	tmpl, err := template.New("camera").Funcs(templateFuncs).Parse(cameraHTML)
	if err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	tmpl.Execute(w, data)
}

// templateFuncs are the helpers the embedded pages use.
var templateFuncs = template.FuncMap{
	"videoLabel": videoLabel,
}

// videoLabel is the badge text for a camera.Video string. "unknown"
// renders empty so cameras that aren't streaming show no second badge.
func videoLabel(video string) string {
	switch video {
	case "live":
		return "live"
	case "idle":
		return "idle"
	case "no_video":
		return "no video"
	default:
		return ""
	}
}

// stateClass is the CSS class for the state badge: the state name,
// plus "degraded" for a camera that claims to be streaming while the
// bridge knows video isn't arriving. StateStreaming only means go2rtc
// accepted the stream, so on its own it paints a dead camera green.
func stateClass(snap camera.Snapshot) string {
	if snap.State == camera.StateStreaming && !snap.StreamOk {
		return "streaming degraded"
	}
	return snap.State.String()
}

// videoTitle is the tooltip behind the video badge: the last go2rtc
// error with its age, or when video last flowed.
func videoTitle(snap camera.Snapshot) string {
	switch {
	case snap.Video == camera.VideoLive:
		// Video is flowing; an old error isn't news.
		return "last video " + formatWhen(snap.LastVideo)
	case snap.LastError != "":
		return formatError(snap)
	case !snap.LastVideo.IsZero():
		return "last video " + formatWhen(snap.LastVideo)
	case snap.Video == camera.VideoIdle:
		return "nobody is pulling this stream"
	default:
		return ""
	}
}

// ONVIF is what the WebUI needs from the ONVIF server.
type ONVIF struct {
	Host string // address of the devices; empty is the bridge's
	User string // ONVIF user; empty is no login
	// Devices has "<port><path>" of the device service by stream name.
	Devices func() map[string]string
	// SetPort gives a device another port; 0 is automatic.
	SetPort func(device string, port int) error
}

// SetONVIF attaches the ONVIF server.
func (s *Server) SetONVIF(o ONVIF) { s.onvif.Store(&o) }

// onvifURL is the device service of one ONVIF device.
type onvifURL struct {
	Device  string // stream name
	URL     string
	Part    string // "substream", "lens 1", or empty for the camera's own
	OwnPort bool   // the port is enough to find it
}

// onvifURLs lists the ONVIF devices of a camera: its own, one for each lens
// and its substream's.
func (s *Server) onvifURLs(bridgeHost string, cam *camera.Camera) []onvifURL {
	info := s.onvif.Load()
	if info == nil {
		return nil
	}
	host := cmp.Or(info.Host, bridgeHost)
	byName := info.Devices()
	var urls []onvifURL
	add := func(device, part string) {
		if d, ok := byName[device]; ok {
			urls = append(urls, onvifURL{
				Device:  device,
				URL:     "http://" + host + ":" + d,
				Part:    part,
				OwnPort: strings.HasSuffix(d, "/onvif/device_service"),
			})
		}
	}
	add(cam.Name(), "")
	for _, l := range s.camMgr.Lenses(cam) {
		add(l.Stream, strings.TrimSpace(l.Suffix))
	}
	add(cam.Name()+go2rtcmgr.SubstreamSuffix, "substream")
	return urls
}

// onvifRow is one ONVIF device on the Settings page. HostPort is empty for a
// device that has no port of its own.
type onvifRow struct {
	Device   string
	Camera   string
	Port     string
	Fixed    bool         // the configuration sets the port
	HostPort template.URL // marked safe: a host with a port looks like a URL scheme
	URL      string
}

// onvifCard is the ONVIF part of the Settings page.
type onvifCard struct {
	User  string
	Ports bool // the ports can be changed here
	Rows  []onvifRow
}

// onvifCard lists the ONVIF devices in the order of the cameras. It is nil
// with ONVIF off.
func (s *Server) onvifCard(bridgeHost string) *onvifCard {
	info := s.onvif.Load()
	if info == nil {
		return nil
	}
	var rows []onvifRow
	for _, cam := range s.camMgr.Cameras() {
		nick := cmp.Or(cam.GetInfo().Nickname, cam.Name())
		for _, u := range s.onvifURLs(bridgeHost, cam) {
			row := onvifRow{Device: u.Device, Camera: nick, URL: u.URL}
			fixed, isFixed := s.cfg.CamONVIFPort(u.Device)
			row.Fixed = isFixed
			if u.Part != "" {
				row.Camera += " (" + u.Part + ")"
			}
			if u.OwnPort {
				hostPort, _, _ := strings.Cut(strings.TrimPrefix(u.URL, "http://"), "/")
				row.HostPort = template.URL(hostPort)
				_, row.Port, _ = net.SplitHostPort(hostPort)
				// The server ignores a port that it can't use.
				row.Fixed = row.Port == strconv.Itoa(fixed)
			}
			rows = append(rows, row)
		}
	}
	return &onvifCard{User: info.User, Ports: s.cfg.ONVIFCameraPorts, Rows: rows}
}

// rtspSubURL is the substream URL, or "" when there is none.
func rtspSubURL(has bool, host string, port int, name string) template.URL {
	if !has {
		return ""
	}
	return template.URL(fmt.Sprintf("rtsp://%s:%d/%s%s", host, port, name, go2rtcmgr.SubstreamSuffix))
}

// formatWhen renders a timestamp as a short relative age, or "never".
func formatWhen(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t).Round(time.Second)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return t.Local().Format("2006-01-02 15:04")
	}
}

// LanSourceLabel spells out a lanresolve.Result.Source for the page
// and for the camera_ip SSE event main.go sends.
func LanSourceLabel(source string) string {
	switch source {
	case "cloud":
		return "the address the Wyze cloud reported"
	case "last":
		return "its last known address"
	case "recent":
		return "an earlier LAN sweep"
	case "neigh":
		return "the kernel's neighbor cache"
	case "sweep":
		return "a LAN sweep"
	case "pinned":
		return "the pinned address"
	case "recheck":
		return "the periodic recheck"
	default:
		return ""
	}
}

// lanResolverLabel is the one-line resolver summary on the detail page.
func (s *Server) lanResolverLabel() string {
	if !s.cfg.LanIPResolve || s.lanResolver == nil {
		return "off (LAN_IP_RESOLVE=false)"
	}
	var engine string
	switch s.lanResolver.Engine() {
	case "arp":
		engine = "ARP engine"
	case "neigh":
		engine = "neighbor-cache engine (no CAP_NET_RAW, so ARP isn't available)"
	default:
		return "no usable engine; cloud addresses are used as-is"
	}
	sweep := "sweep on"
	if !s.cfg.LanIPSweep {
		sweep = "sweep off"
	}
	recheck := "recheck off"
	if s.cfg.LanIPRecheck > 0 {
		recheck = "recheck every " + shortDuration(s.cfg.LanIPRecheck)
	}
	return engine + ", " + sweep + ", " + recheck
}

// shortDuration is time.Duration.String without the zero tail: "2m"
// rather than "2m0s", "1h" rather than "1h0m0s".
func shortDuration(d time.Duration) string {
	out := d.String()
	if strings.HasSuffix(out, "m0s") {
		out = strings.TrimSuffix(out, "0s")
	}
	if strings.HasSuffix(out, "h0m") {
		out = strings.TrimSuffix(out, "0m")
	}
	return out
}

// formatError renders the last stream error with its age, or "none".
func formatError(snap camera.Snapshot) string {
	if snap.LastError == "" {
		return "none"
	}
	return snap.LastError + " (" + formatWhen(snap.LastErrorAt) + ")"
}

const indexHTML = `<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>Wyze Bridge</title>
    <link rel="icon" type="image/png" href="{{.BasePath}}/favicon.ico">
    <link rel="stylesheet" href="{{.BasePath}}/static/style.css">
    <script>window.__BASE_PATH = '{{.BasePath}}';try{var t=localStorage.getItem('wb-theme');if(t)document.documentElement.setAttribute('data-theme',t);t=localStorage.getItem('wb-tiles');if(t)document.documentElement.setAttribute('data-tiles',t)}catch(e){}</script>
    <script type="module" src="{{.BasePath}}/static/video-stream.js"></script>
</head>
<body>
    <header>
        <a class="brand" href="{{.BasePath}}/"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="7" width="15" height="11" rx="2"/><path d="M17 10.5 22 8v8l-5-2.5z"/><circle cx="9.5" cy="12.5" r="2.5"/></svg><h1>Wyze Bridge</h1><span class="version">v{{.Version}}</span></a>
        <div class="chips" id="chips" aria-live="polite">
            <span class="chip" data-chip="cameras"><b>{{len .Cameras}}</b> cameras</span>
            <span class="chip live{{if eq .Live 0}} zero{{end}}" data-chip="live"><b>{{.Live}}</b> live</span>
            <span class="chip warn{{if eq .NoVideo 0}} zero{{end}}" data-chip="no_video"><b>{{.NoVideo}}</b> no video</span>
            <span class="chip{{if not .Ignored}} zero{{end}}" data-chip="ignored"><b>{{len .Ignored}}</b> ignored</span>
        </div>
        <div class="search"><input type="search" id="search" placeholder="Filter cameras…" aria-label="Filter cameras by name, model or IP" autocomplete="off"></div>
        <nav class="header-nav">
            <a href="{{.BasePath}}/alerts" title="Motion and sound alerts">Alerts</a>
            <a href="{{.BasePath}}/metrics" title="Metrics, issues, events">Metrics</a>
            <a href="{{.BasePath}}/settings" title="Camera rules: network scope, names, MACs, models">Settings</a>
            <button type="button" id="tiles-btn" class="tiles-btn" title="Size of the tiles in this browser: small, medium or large">▦ Small</button>
            <button type="button" id="lock-btn" class="lock-btn" data-locked="{{.Locked}}" title="{{if .Locked}}Tiles are locked; click to arrange{{else}}Drag the ⠿ handle to arrange; click to lock{{end}}">{{if .Locked}}🔒 Locked{{else}}🔓 Arrange{{end}}</button>
            <button type="button" id="discover-btn" class="discover-btn" title="Re-poll Wyze API for added/removed cameras">↻ Rediscover</button>
            <button type="button" id="theme-btn" class="theme-btn" title="Switch between light and dark" aria-label="Toggle light/dark theme"><svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 3a9 9 0 0 1 0 18z" fill="currentColor" stroke="none"/></svg></button>
        </nav>
    </header>
    <main>
        <div class="camera-grid {{if .Locked}}locked{{else}}arranging{{end}}" id="camera-grid">
        {{range .Cameras}}
            <div class="camera-card" data-cam="{{.Name}}" data-tile="{{.Tile}}"{{if .Manual}} data-manual="1"{{end}} data-state="{{.State}}" data-search="{{.Nickname}} {{.ModelName}} {{.Model}} {{.IP}}">
                <span class="drag-handle" title="Drag to reorder" aria-label="Drag to reorder">⠿</span>
                <button type="button" class="rotate-btn" data-cam="{{.Name}}" title="Rotate the picture a quarter turn (this page only)" aria-label="Rotate picture">⟳</button>
                <div class="camera-preview" data-rot="{{.Rotation}}">
                    {{if .Lens}}<div class="lens" data-lens="{{.Lens}}" style="{{.LensStyle}}">{{end}}
                    {{if and (eq .State "streaming") (not .Manual)}}
                    <video-rtc{{if .HEVC}} data-hevc{{end}}{{with .H264URL}} data-h264="{{.}}"{{end}}{{with .Curve}} data-curve="{{.}}"{{end}}{{if .Straighten}} straighten{{end}} src="{{.Go2RTCURL}}" data-poster="{{.SnapshotURL}}" mode="mse" buffer="2.5" muted></video-rtc>
                    {{else}}
                    <img src="{{.SnapshotURL}}{{if .Manual}}?cached=1{{end}}" alt="{{.Nickname}}" loading="lazy"
                         onerror="this.style.display='none'">
                    <template class="player"><video-rtc{{if .HEVC}} data-hevc{{end}}{{with .H264URL}} data-h264="{{.}}"{{end}}{{with .Curve}} data-curve="{{.}}"{{end}}{{if .Straighten}} straighten{{end}} src="{{.Go2RTCURL}}" data-poster="{{.SnapshotURL}}" mode="mse" buffer="2.5" muted></video-rtc></template>
                    {{end}}
                    {{if .Lens}}</div>{{end}}
                    <span class="state-badge {{.StateClass}}" data-cam="{{.Name}}" title="{{.VideoTitle}}">{{.State}}</span>
                    <span class="video-badge {{.Video}}" data-cam="{{.Name}}" title="{{.VideoTitle}}">{{videoLabel .Video}}</span>
                    <a class="camera-preview-overlay" href="{{$.BasePath}}/camera/{{.Name}}{{if .Lens}}?lens={{.Lens}}{{end}}" aria-label="{{.Nickname}} details"></a>
                    {{if .Manual}}<button type="button" class="play-btn" title="Wake the camera and play its video" aria-label="Play {{.Nickname}}">▶ Play</button>{{end}}
                    <button type="button" class="reconnect-btn" data-cam="{{.Name}}" title="Connect to the camera now, without the retry wait">Reconnect</button>
                </div>
                <a href="{{$.BasePath}}/camera/{{.Name}}{{if .Lens}}?lens={{.Lens}}{{end}}" class="camera-info">
                    <h3>{{.Nickname}}</h3>
                    <p>{{.ModelName}} &middot; {{.Quality}}{{if .IP}} &middot; <span class="cam-ip">{{.IP}}</span>{{end}}</p>
                </a>
                <p class="lan-hint" data-cam="{{.Name}}"{{if not .LanAbsent}} hidden{{end}}>Not on this LAN? <span class="lan-hint-misses">{{.LanMisses}}</span> sweeps didn't hear it. <button type="button" class="ignore-btn hint" data-cam="{{.Name}}" data-nickname="{{.Nickname}}" title="Stop connecting to it and hide it; restore from the list below">Ignore it</button></p>
                <div class="camera-links">
                    <button type="button" class="copy-btn" data-url="{{.RTSPURL}}" title="Click to copy RTSP URL (paste into VLC or ffmpeg)">RTSP</button>
                    <button type="button" class="copy-btn" data-url="{{.HLSURL}}" title="Click to copy HLS URL (paste into VLC or an HLS player — Chrome/Firefox can't play HLS natively)">HLS</button>
                    <button type="button" class="snap-btn" data-cam="{{.Name}}" title="Take snapshot (saves to SNAPSHOT_PATH)" aria-label="Take snapshot">📷</button>
                    <button type="button" class="record-btn {{if .Recording}}on{{end}}" data-cam="{{.Name}}" data-recording="{{.Recording}}" title="{{if .Recording}}Stop recording{{else}}Start recording{{end}}" aria-label="{{if .Recording}}Stop recording{{else}}Start recording{{end}}">{{if .Recording}}⏹{{else}}⏺{{end}}</button>
                    <button type="button" class="ignore-btn" data-cam="{{.Name}}" data-nickname="{{.Nickname}}" title="Ignore this camera (stops reconnecting, hides it; restore from the list below)" aria-label="Ignore camera">🚫</button>
                </div>
            </div>
        {{else}}
            <div class="no-cameras">
                <p>No cameras found. Check your Wyze credentials and network connectivity.</p>
            </div>
        {{end}}
        </div>
        {{if .Ignored}}
        <details class="ignored" id="ignored">
            <summary>Ignored cameras ({{len .Ignored}}) <small>not connected, not shown, not retried</small></summary>
            <table>
                <tr><th>Camera</th><th>Model</th><th>MAC</th><th>Since</th><th></th></tr>
                {{range .Ignored}}
                <tr data-mac="{{.MAC}}">
                    <td>{{.Nickname}}</td>
                    <td>{{.Model}}</td>
                    <td><code>{{.MAC}}</code></td>
                    <td>{{.Since}}</td>
                    <td><button type="button" class="restore-btn" data-mac="{{.MAC}}" title="Stop ignoring and rediscover">Restore</button></td>
                </tr>
                {{end}}
            </table>
        </details>
        {{end}}
        {{if .Excluded}}
        <details class="ignored excluded" id="excluded">
            <summary>Excluded by rules ({{len .Excluded}}) <small>not connected, not shown &middot; <a href="{{.BasePath}}/settings">change the rules</a></small></summary>
            <table>
                <tr><th>Camera</th><th>Model</th><th>MAC</th><th>IP</th><th>Why</th></tr>
                {{range .Excluded}}
                <tr data-mac="{{.MAC}}">
                    <td>{{.Nickname}}</td>
                    <td>{{.Model}}</td>
                    <td><code>{{.MAC}}</code></td>
                    <td><code>{{.IP}}</code></td>
                    <td>{{.Reason}}</td>
                </tr>
                {{end}}
            </table>
        </details>
        {{end}}
    </main>
    <script src="{{.BasePath}}/static/app.js"></script>
</body>
</html>`

const cameraHTML = `<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>{{.Nickname}} - Wyze Bridge</title>
    <link rel="icon" type="image/png" href="{{.BasePath}}/favicon.ico">
    <link rel="stylesheet" href="{{.BasePath}}/static/style.css">
    <script>window.__BASE_PATH = '{{.BasePath}}';try{var t=localStorage.getItem('wb-theme');if(t)document.documentElement.setAttribute('data-theme',t)}catch(e){}</script>
    <script type="module" src="{{.BasePath}}/static/video-stream.js"></script>
</head>
<body>
    <header>
        <a href="{{.BasePath}}/" class="back">&larr; All cameras</a>
        <h1>{{.Nickname}}</h1>
        <span class="version">{{.ModelName}}</span>
        <nav class="header-nav" style="margin-left:auto">
            <a href="{{.BasePath}}/alerts" title="Motion and sound alerts">Alerts</a>
            <a href="{{.BasePath}}/metrics" title="Metrics, issues, events">Metrics</a>
            <button type="button" id="theme-btn" class="theme-btn" title="Switch between light and dark" aria-label="Toggle light/dark theme"><svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 3a9 9 0 0 1 0 18z" fill="currentColor" stroke="none"/></svg></button>
        </nav>
    </header>
    <main class="camera-detail">
        <div class="camera-stage">
            <div class="player-container" data-rot="{{.Rotation}}" data-cam="{{.Name}}">
                {{if .Lens}}<div class="lens" data-lens="{{.Lens}}" style="{{.LensStyle}}">{{end}}
                <video-rtc{{if .HEVC}} data-hevc{{end}}{{with .H264URL}} data-h264="{{.}}"{{end}}{{with .Curve}} data-curve="{{.}}"{{end}}{{if .Straighten}} straighten{{end}} src="{{.Go2RTCURL}}"></video-rtc>
                {{if .Lens}}</div>{{end}}
            </div>
            <div class="actions camera-toolbar">
                {{if .Lenses}}
                <span class="button-group" role="group" aria-label="Lens">
                    <button type="button"{{if not .Lens}} class="active"{{end}} onclick="location.href='{{.BasePath}}/camera/{{.Name}}'">Both lenses</button>
                    {{range .Lenses}}<button type="button"{{if eq .Number $.Lens}} class="active"{{end}} onclick="location.href='{{$.BasePath}}/camera/{{$.Name}}?lens={{.Number}}'">Lens {{.Number}}</button>
                    {{end}}
                </span>
                {{end}}
                <button type="button" class="drawer-btn" id="drawer-btn" aria-expanded="false" aria-controls="camera-settings" title="Settings on the camera itself">⚙ Camera settings</button>
                <button type="button" class="full-btn" title="Show the picture on the full screen (Esc to leave)">Full screen</button>
                <button type="button" class="snap-btn" data-cam="{{.Name}}" title="Take snapshot (saves to SNAPSHOT_PATH)">📷 Snapshot</button>
                <button type="button" class="record-btn {{if .Recording}}on{{end}}" data-cam="{{.Name}}" data-recording="{{.Recording}}">{{if .Recording}}⏹ Stop Recording{{else}}⏺ Start Recording{{end}}</button>
                {{if .Curve}}<button type="button" class="straighten-btn{{if .Straighten}} active{{end}}" data-cam="{{.Name}}" aria-pressed="{{.Straighten}}" title="Remove the curve of the wide lens, on this page and in the snapshots"><svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="2" width="10" height="10" rx="1"/><circle cx="17" cy="17" r="5"/><path d="M16 3h2a3 3 0 0 1 3 3v2M8 21H6a3 3 0 0 1-3-3v-2"/></svg> Straighten</button>{{end}}
                {{if .TakesQuality}}<span class="button-group" role="group" aria-label="Video quality">
                    <button onclick="setQuality('{{.Name}}', 'hd')">HD</button>
                    <button onclick="setQuality('{{.Name}}', 'sd')">SD</button>
                </span>{{end}}
                <span class="button-group" role="group" aria-label="Audio">
                    <button type="button" class="act-btn{{if .Audio}} active{{end}}" data-cam="{{.Name}}" data-action="audio" data-body='{"enabled":true}' data-property="audio" data-value="on">Audio on</button>
                    <button type="button" class="act-btn{{if not .Audio}} active{{end}}" data-cam="{{.Name}}" data-action="audio" data-body='{"enabled":false}' data-property="audio" data-value="off">Audio off</button>
                </span>
                <span class="button-group" role="group" aria-label="Stream">
                    <button onclick="restartStream('{{.Name}}')" title="Delete and re-add the go2rtc stream">Restart Stream</button>
                    <button type="button" class="act-btn" data-cam="{{.Name}}" data-action="stream" data-body='{"action":"stop"}' title="Remove the go2rtc stream; the bridge stops connecting until Start">Stop</button>
                    <button type="button" class="act-btn" data-cam="{{.Name}}" data-action="stream" data-body='{"action":"start"}' title="Add the go2rtc stream again">Start</button>
                </span>
            </div>
            {{if .HEVC}}
            <div class="lan-hint" id="hevc-hint" hidden>This camera sends H.265, which this browser does not play. In <b>Camera settings</b>, <b>Bridge</b>, set <b>Substream</b> to H.264, and this page plays the substream.</div>
            {{end}}
            {{if .Speak}}
            <div class="speak" data-cam="{{.Name}}">
                <h3 class="controls-title">Voice message <small class="speak-status" aria-live="polite"></small></h3>
                <div class="speak-row actions">
                    <button type="button" class="speak-rec" title="Record, then press again to send">&#127908; Record</button>
                    <button type="button" class="speak-upload" title="Send an audio file (max 60s)">&#128193; Send file</button>
                    <input type="file" class="speak-file" accept="audio/*" hidden>
                </div>
            </div>
            {{end}}
        </div>
        <div class="camera-meta">
            <table>
                <tr><td>Model</td><td>{{.ModelName}} ({{.Model}})</td></tr>
                <tr><td>State</td><td><span class="state-badge {{.StateClass}}" data-cam="{{.Name}}" title="{{.VideoTitle}}">{{.State}}</span> <span class="video-badge {{.Video}}" data-cam="{{.Name}}" title="{{.VideoTitle}}">{{videoLabel .Video}}</span></td></tr>
                <tr><td>Last video</td><td class="cam-last-video" data-cam="{{.Name}}">{{.LastVideo}}</td></tr>
                <tr><td>Last error</td><td class="cam-last-error" data-cam="{{.Name}}">{{.LastError}}</td></tr>
                <tr><td>Quality</td><td id="quality">{{.Quality}}</td></tr>
                <tr><td>Audio</td><td>{{.Audio}}</td></tr>
                <tr><td>IP</td><td class="cam-ip" data-cam="{{.Name}}">{{.IP}}</td></tr>
                <tr><td>MAC</td><td>{{.MAC}}</td></tr>
                <tr><td>Firmware</td><td>{{.FWVersion}}</td></tr>
                {{if .Battery}}<tr><td>Battery</td><td>{{.Battery}}</td></tr>{{end}}
                {{if .SDCard}}<tr><td>SD card</td><td>{{.SDCard}}</td></tr>{{end}}
                <tr><td>Alerts</td><td><a href="{{.BasePath}}/alerts?camera={{.Name}}">View motion/sound alerts</a></td></tr>
            </table>
            <h3 class="controls-title">Network <small>(where the bridge thinks this camera is)</small></h3>
            <table class="network-box" data-cam="{{.Name}}">
                {{if .LanDialed}}
                <tr><td>Cloud says</td><td class="cam-cloud-ip">{{if .CloudIP}}{{.CloudIP}}{{else}}no address{{end}}</td></tr>
                <tr><td>Verified</td><td class="cam-lan-status">{{if .LanSource}}{{.LanVerified}} via {{.LanSource}}{{else}}never{{end}}{{if gt .LanMisses 0}}; {{.LanMisses}} LAN sweep{{if gt .LanMisses 1}}s{{end}} in a row didn't hear it{{end}}</td></tr>
                <tr><td>Resolver</td><td>{{.LanResolver}}</td></tr>
                <tr><td>Pinned</td><td>
                    <form class="pin-form" data-cam="{{.Name}}" autocomplete="off">
                        <input type="text" class="pin-ip" name="ip" value="{{.PinnedIP}}" placeholder="e.g. 192.168.4.151" inputmode="decimal" spellcheck="false" aria-label="Pinned address">
                        <button type="submit" class="pin-btn">Pin</button>
                        <button type="button" class="unpin-btn"{{if not .PinnedIP}} hidden{{end}}>Clear</button>
                        <small>Use this address no matter what the cloud or the resolver say (for a camera ARP can't reach).</small>
                    </form>
                </td></tr>
                {{else}}
                <tr><td>Resolver</td><td>not used: this camera isn't dialed on the LAN</td></tr>
                {{end}}
            </table>
            <div class="stream-urls">
                <h3>Stream URLs <small>(click to copy)</small></h3>
                <code class="copy-btn" data-url="{{.RTSPURL}}" title="Click to copy">{{.RTSPURL}}</code>
                <code class="copy-btn" data-url="{{.HLSURL}}" title="Click to copy">{{.HLSURL}}</code>
                {{if .RTSPSubURL}}<code class="copy-btn" data-url="{{.RTSPSubURL}}" title="Click to copy (substream)">{{.RTSPSubURL}}</code>{{end}}
                {{range $i, $u := .LensURLs}}<code class="copy-btn" data-url="{{$u}}" title="Click to copy ({{(index $.Lenses $i).Nickname}})">{{$u}}</code>
                {{end}}
                {{range .ONVIFURLs}}<code class="copy-btn" data-url="{{.URL}}" title="Click to copy (ONVIF device{{with .Part}}, {{.}}{{end}})">{{.URL}}</code>
                {{end}}
            </div>
        </div>
        <aside class="settings-drawer camera-controls" id="camera-settings" data-cam="{{.Name}}" aria-label="Camera settings" tabindex="-1" hidden>
            <div class="drawer-head">
                <h2>Camera settings</h2>
                <button type="button" class="drawer-close" id="drawer-close" title="Close (Esc)" aria-label="Close">&times;</button>
            </div>
            <div class="drawer-tabs" role="tablist">
                {{range $i, $t := .Tabs}}<button type="button" role="tab" id="tab-{{$i}}" aria-controls="panel-{{$i}}" aria-selected="{{if $i}}false{{else}}true{{end}}"{{if $i}} tabindex="-1"{{end}}>{{$t.Name}}</button>
                {{end}}
            </div>
            {{range $i, $t := .Tabs}}
            <div class="drawer-panel" role="tabpanel" id="panel-{{$i}}" aria-labelledby="tab-{{$i}}"{{if $i}} hidden{{end}}>
                {{if .PTZ}}
                <div class="ptz" data-cam="{{$.Name}}">
                    <p class="ptz-pos" aria-live="polite"></p>
                    <div class="ptz-pad">
                        <button type="button" class="ptz-btn ptz-up" data-dir="up" title="Tilt up (hold)" aria-label="Tilt up">&#9650;</button>
                        <button type="button" class="ptz-btn ptz-left" data-dir="left" title="Pan left (hold)" aria-label="Pan left">&#9664;</button>
                        <button type="button" class="ptz-btn ptz-home" data-ptz-home title="{{if $.TUTKSettings}}Recalibrate and return home (~20s){{else}}Go to the home waypoint{{end}}" aria-label="Home">&#8962;</button>
                        <button type="button" class="ptz-btn ptz-right" data-dir="right" title="Pan right (hold)" aria-label="Pan right">&#9654;</button>
                        <button type="button" class="ptz-btn ptz-down" data-dir="down" title="Tilt down (hold)" aria-label="Tilt down">&#9660;</button>
                    </div>
                    <label class="ptz-degrees">Step {{if not $.TUTKSettings}}about {{end}}<select class="ptz-step"><option value="5">5&deg;</option><option value="15" selected>15&deg;</option><option value="30">30&deg;</option></select></label>
                    {{if $.TUTKSettings}}<label class="ptz-speed" title="Some cameras have only one speed">Speed while held <input type="range" min="1" max="9" value="5"></label>{{end}}
                    <p class="ptz-hint">Tap to step; hold to move continuously. Arrow keys work too.</p>
                </div>
                <div class="control">
                    <span class="control-label">{{if $.TUTKSettings}}Cruise point{{else}}Waypoint{{end}}</span>
                    <span class="button-group" role="group" aria-label="{{if $.TUTKSettings}}Cruise point{{else}}Waypoint{{end}}">
                        <button type="button" class="act-btn" data-cam="{{$.Name}}" data-action="ptz" data-body='{"action":"point","point":1}' title="Go to the point stored in the Wyze app">1</button>
                        <button type="button" class="act-btn" data-cam="{{$.Name}}" data-action="ptz" data-body='{"action":"point","point":2}'>2</button>
                        <button type="button" class="act-btn" data-cam="{{$.Name}}" data-action="ptz" data-body='{"action":"point","point":3}'>3</button>
                        <button type="button" class="act-btn" data-cam="{{$.Name}}" data-action="ptz" data-body='{"action":"point","point":4}'>4</button>
                    </span>
                </div>
                {{end}}
                {{range .Controls}}
                <div class="control" data-control="{{.Property}}"{{if .Hidden}} hidden{{end}}>
                    <span class="control-label">{{.Label}}</span>
                    {{if .Options}}
                    <span class="button-group" role="group" aria-label="{{.Label}}">
                        {{$c := .}}{{range .Options}}{{if $c.Press}}<button type="button" class="act-btn" data-cam="{{$.Name}}" data-action="property" data-body='{"property":"{{$c.Property}}","value":"{{.Value}}"}'>{{.Label}}</button>
                        {{else}}<button type="button" class="prop-btn{{if .Confirm}} danger{{end}}" data-cam="{{$.Name}}" data-property="{{$c.Property}}" data-value="{{.Value}}"{{with .Hint}} title="{{.}}"{{end}}{{with .Confirm}} data-confirm="{{$.Nickname}}: {{.}}"{{end}}>{{.Label}}</button>
                        {{end}}{{end}}
                    </span>
                    {{else}}
                    <form class="prop-num" data-cam="{{$.Name}}" data-property="{{.Property}}" autocomplete="off"><input {{if .Color}}type="color"{{else}}type="number" min="{{.Min}}" max="{{.Max}}"{{if .Step}} step="{{.Step}}"{{end}} placeholder="{{.Min}}-{{.Max}}"{{end}} required aria-label="{{.Label}}{{with .Unit}} in {{.}}{{end}}">{{with .Unit}} <small>{{.}}</small>{{end}} <button type="submit">Set</button></form>
                    {{end}}
                </div>
                {{end}}
                {{if .Bridge}}<p class="option-hint">Settings of the bridge for this camera, saved at once. Default uses the bridge's configuration.</p>{{end}}
                {{range .Bridge}}
                <div class="control bridge-option">
                    <span class="control-label">{{.Label}}<small class="option-hint">{{.Hint}}</small></span>
                    <span class="button-group" role="group" aria-label="{{.Label}}">
                        {{$o := .}}{{range .Choices}}<button type="button" class="act-btn{{if eq .Value $o.Saved}} active{{end}}" data-cam="{{$.Name}}" data-action="option" data-body='{"option":"{{$o.Name}}","value":"{{.Value}}"}' data-property="option_{{$o.Name}}" data-value="{{.Value}}"{{if $o.Reload}} data-reload{{end}}>{{.Label}}</button>
                        {{end}}
                    </span>
                </div>
                {{end}}
                {{if .Device}}
                {{if $.TUTKSettings}}
                <div class="control">
                    <span class="control-label">Photo</span>
                    <button type="button" class="act-btn" data-cam="{{$.Name}}" data-action="photo" title="Save a photo to the camera's microSD card">Take photo</button>
                </div>
                {{end}}
                {{if $.Power}}
                <div class="control">
                    <span class="control-label">Power</span>
                    <span class="button-group" role="group" aria-label="Power">
                        <button type="button" class="act-btn{{if eq $.PowerState "on"}} active{{end}}" data-cam="{{$.Name}}" data-action="power" data-body='{"state":"on"}' data-property="power" data-value="on">On</button>
                        <button type="button" class="act-btn{{if eq $.PowerState "off"}} active{{end}}" data-cam="{{$.Name}}" data-action="power" data-body='{"state":"off"}' data-property="power" data-value="off" data-confirm="Turn {{$.Nickname}} off? It stops streaming until you turn it on.">Off</button>
                    </span>
                </div>
                {{end}}
                <div class="control">
                    <span class="control-label">Restart the camera</span>
                    <button type="button" class="reboot-btn danger" data-cam="{{$.Name}}" data-nickname="{{$.Nickname}}" title="Reboot the camera itself (takes a minute to come back)">⟲ Reboot camera</button>
                </div>
                {{end}}
            </div>
            {{end}}
            {{if .Readback}}<p class="settings-state" id="settings-state" aria-live="polite"></p>{{end}}
        </aside>
    </main>
    <script src="{{.BasePath}}/static/app.js"></script>
</body>
</html>`

const settingsHTML = `<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>Settings - Wyze Bridge</title>
    <link rel="icon" type="image/png" href="{{.BasePath}}/favicon.ico">
    <link rel="stylesheet" href="{{.BasePath}}/static/style.css">
    <script>window.__BASE_PATH = '{{.BasePath}}';try{var t=localStorage.getItem('wb-theme');if(t)document.documentElement.setAttribute('data-theme',t)}catch(e){}</script>
</head>
<body>
    <header>
        <a href="{{.BasePath}}/" class="back">&larr; All cameras</a>
        <h1>Settings</h1>
        <span class="version">v{{.Version}}</span>
        <nav class="header-nav" style="margin-left:auto">
            <a href="{{.BasePath}}/metrics" title="Metrics, issues, events">Metrics</a>
            <button type="button" id="theme-btn" class="theme-btn" title="Switch between light and dark" aria-label="Toggle light/dark theme"><svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 3a9 9 0 0 1 0 18z" fill="currentColor" stroke="none"/></svg></button>
        </nav>
    </header>
    <main class="settings">
        <form id="rules-form" class="settings-card" autocomplete="off">
            <h2>Camera rules</h2>
            <p class="settings-intro">Which of the cameras on your Wyze account this bridge should bother with. Saved in the state file and applied right away; the env filters{{if .EnvFilters}} ({{.EnvFilters}}){{end}} still run first, and the 🚫 ignore list still applies on top.</p>

            <fieldset>
                <legend>Network scope</legend>
                <label class="radio"><input type="radio" name="scope" value="any"{{if ne .Scope "local"}} checked{{end}}> <span><b>Any address</b> <small>bridge every camera the cloud lists (today's behavior)</small></span></label>
                <label class="radio"><input type="radio" name="scope" value="local"{{if eq .Scope "local"}} checked{{end}}> <span><b>Local subnets only</b> <small>skip cameras whose address isn't on this bridge's network, which is what another house's cameras look like. A camera the cloud has no address for is kept.</small></span></label>
                <label class="field">Extra subnets that count as local <small>one CIDR per line, for a camera VLAN this container doesn't sit on</small>
                    <textarea name="subnets" rows="2" placeholder="192.168.20.0/24">{{.Subnets}}</textarea></label>
                <p class="settings-note">Detected on this host: <code>{{if .Detected}}{{.Detected}}{{else}}nothing yet{{end}}</code>{{if not .Detected}} &middot; until a subnet is known the scope excludes nothing{{end}}. If that isn't your LAN (the container is on a Docker bridge network, say) list your LAN's CIDR above; TUTK cameras need <code>network_mode: host</code> anyway.</p>
            </fieldset>

            <fieldset>
                <legend>Cameras by name, MAC or model</legend>
                <div class="settings-grid">
                    <label class="field">Names <small>one per line, <code>*</code> matches anything, case doesn't matter</small>
                        <textarea name="names" rows="4" placeholder="Pet Cam*&#10;Mom's Porch">{{.Names}}</textarea></label>
                    <label class="field">MACs <small>one per line</small>
                        <textarea name="macs" rows="4" placeholder="D03F2700CA04">{{.MACs}}</textarea></label>
                    <label class="field">Models <small>code or name, one per line</small>
                        <textarea name="models" rows="4" placeholder="WYZE_CAKP2JFUS&#10;V4">{{.Models}}</textarea></label>
                </div>
                <label class="radio"><input type="radio" name="block" value="true"{{if .Block}} checked{{end}}> <span><b>Block the cameras listed</b> <small>everything else is bridged</small></span></label>
                <label class="radio"><input type="radio" name="block" value="false"{{if not .Block}} checked{{end}}> <span><b>Only bridge the cameras listed</b> <small>everything else is excluded; with empty lists nothing is excluded</small></span></label>
            </fieldset>

            <div class="settings-actions">
                <button type="submit" class="primary" id="rules-save">Save and apply</button>
                <span id="rules-status" class="settings-status" aria-live="polite"></span>
            </div>
        </form>

        <section class="settings-card" id="quality-card">
            <h2>Video quality</h2>
            <p class="settings-intro">HD is the camera's best picture: 1080p on a V3, 2K on the 2K models. SD is 360p at a much lower bitrate, which is easier on a camera with weak Wi-Fi. Each camera has one stream, so this is what the dashboard, Home Assistant, RTSP and recordings all get. A change is saved and applied right away, and that camera's stream restarts once. <b>Default</b> follows <code>QUALITY</code> / <code>QUALITY_&lt;CAM&gt;</code> from the environment.</p>
            <p class="quality-all">Every camera: <button type="button" data-all="hd">HD</button> <button type="button" data-all="sd">SD</button> <button type="button" data-all="">Default</button></p>
            <table class="excluded-table quality-table" id="quality-table">
                <thead><tr><th>Camera</th><th>Model</th><th>Quality</th><th></th></tr></thead>
                <tbody>
                {{range .Quality}}
                <tr><td>{{.Nickname}}</td><td>{{.Model}}</td><td>{{if .TUTK}}<select class="quality-select" data-cam="{{.Name}}" aria-label="Quality for {{.Nickname}}"><option value=""{{if eq .Saved ""}} selected{{end}}>Default ({{.Default}})</option><option value="hd"{{if eq .Saved "hd"}} selected{{end}}>HD</option><option value="sd"{{if eq .Saved "sd"}} selected{{end}}>SD</option></select>{{else}}<span class="quality-na">set by the camera</span>{{end}}</td><td class="quality-status" aria-live="polite"></td></tr>
                {{else}}
                <tr class="empty"><td colspan="4">No cameras discovered yet.</td></tr>
                {{end}}
                </tbody>
            </table>
        </section>

        <section class="settings-card" id="onvif-card">
            <h2>ONVIF devices <small>(click to copy)</small></h2>
            {{with .ONVIFInfo}}
            <p class="settings-intro">Add each camera to your NVR as its own device. An NVR that takes only a host and a port needs a port for each camera: turn on <code>ONVIF_CAMERA_PORTS</code> (add-on: <b>Camera Ports</b> in the <b>onvif</b> section). UniFi Protect takes only one camera from each IP address: a second one from this bridge replaces the first.</p>
            <p class="settings-note">{{if .User}}The NVR must log in as <code>{{.User}}</code>, with that user's password from the configuration. Enter them in the NVR's own fields, not in the address.{{else}}No ONVIF user is set, so anyone on the network can use these devices.{{end}}</p>
            {{if .Ports}}<p class="settings-note">A changed port works right away and is saved. Change the address in the NVR too. An empty port picks the next free one.</p>{{end}}
            <table class="excluded-table" id="onvif-table">
                <thead><tr><th>Camera</th>{{if .Ports}}<th>Port</th>{{end}}<th>Host and port</th><th>Full address</th></tr></thead>
                <tbody>
                {{range .Rows}}
                <tr><td>{{.Camera}}</td>{{if $.ONVIFInfo.Ports}}<td>{{if .Fixed}}{{.Port}} <small>set in the configuration</small>{{else}}<form class="onvif-port" data-device="{{.Device}}" autocomplete="off"><input type="number" name="port" min="1" max="65535" value="{{.Port}}" aria-label="ONVIF port of {{.Camera}}"> <button type="submit">Save</button> <span class="quality-status" aria-live="polite"></span></form>{{end}}</td>{{end}}<td>{{if .HostPort}}<code class="copy-btn" data-url="{{.HostPort}}" title="Click to copy">{{.HostPort}}</code>{{else}}needs the full address{{end}}</td><td><code class="copy-btn" data-url="{{.URL}}" title="Click to copy">{{.URL}}</code></td></tr>
                {{else}}
                <tr class="empty"><td colspan="{{if .Ports}}4{{else}}3{{end}}">No ONVIF devices yet.</td></tr>
                {{end}}
                </tbody>
            </table>
            {{else}}
            <p class="settings-intro">ONVIF is off. To serve the cameras to an NVR, set <code>ONVIF_ENABLED=true</code> (add-on: <b>Enable ONVIF</b> in the <b>onvif</b> section).</p>
            {{end}}
        </section>

        <section class="settings-card">
            <h2>Excluded right now <small>by these rules, as of the last discovery</small></h2>
            <table class="excluded-table" id="excluded-table">
                <thead><tr><th>Camera</th><th>Model</th><th>MAC</th><th>IP</th><th>Why</th></tr></thead>
                <tbody>
                {{range .Excluded}}
                <tr><td>{{.Nickname}}</td><td>{{.Model}}</td><td><code>{{.MAC}}</code></td><td><code>{{.IP}}</code></td><td>{{.Reason}}</td></tr>
                {{else}}
                <tr class="empty"><td colspan="5">Nothing. Every camera that passed the env filters is bridged.</td></tr>
                {{end}}
                </tbody>
            </table>
        </section>

        <section class="settings-card" id="ha-dashboard-card">
            <h2>Home Assistant dashboard</h2>
            {{if .MQTT}}
            <p class="settings-intro">A full Lovelace dashboard for the cameras the bridge has now, with the MQTT entities it publishes. In Home Assistant, add a new dashboard from scratch, open it, click the pencil, then the three-dot menu &gt; <b>Raw configuration editor</b>. Replace all of the text with the file's text and save.</p>
            <p><a href="{{.BasePath}}/dashboard.yaml" download="wyze_bridge_dashboard.yaml">Download dashboard.yaml</a></p>
            {{else}}
            <p class="settings-intro">The dashboard uses the entities the bridge publishes over MQTT. MQTT is off, so there is no dashboard.</p>
            {{end}}
        </section>
    </main>
    <script src="{{.BasePath}}/static/app.js"></script>
</body>
</html>`
