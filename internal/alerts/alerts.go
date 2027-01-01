// Package alerts mirrors Wyze cloud motion/sound events locally: it polls
// get_event_list, downloads each event's snapshot (and clip, when Wyze
// recorded one) before the signed URLs expire, and keeps an index the
// WebUI renders as the Alerts page.
package alerts

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// mediaUserAgent is required by prod-sight-safe-auth.wyze.com: unknown
// User-Agents get a misleading 401 "Access token is invalid". The URL's
// signed `st` query is the only credential; no Authorization header.
const mediaUserAgent = "okhttp/4.9.3"

// pageSize is what wyzeapi.GetEventList asks for per call.
const pageSize = 20

const (
	// listOverlap is how far before the last stored event a poll starts. Wyze
	// lists an event some seconds late, so an older event can follow a newer
	// one, and it changes the kind and the tags of an event after that.
	listOverlap = 2 * time.Minute
	// retryEvery is the shortest time between two questions for the missing
	// parts of the stored alerts.
	retryEvery = time.Minute
	// slowPoll is the longest wait that errors and rate limits can cause.
	slowPoll = time.Minute
	// reportAge is how old an event can be, above the poll interval, and
	// still be reported to OnDetect. After a restart the events of the last
	// day come in.
	reportAge = 2 * time.Minute
)

// EventLister is satisfied by *wyzeapi.Client.
type EventLister interface {
	GetEventList(macs []string, beginTimeMS, endTimeMS int64) ([]map[string]any, error)
	GetEventsByID(ids []string) ([]map[string]any, error)
}

// Camera identifies a camera whose events we mirror.
type Camera struct {
	Name     string // normalized bridge name, e.g. front_porch_cam
	Nickname string
	MAC      string
}

// CameraSource lists the current cameras.
type CameraSource func() []Camera

// Alert is one mirrored event.
type Alert struct {
	ID       string   `json:"id"`
	Camera   string   `json:"camera"`
	Nickname string   `json:"nickname"`
	Time     int64    `json:"ts"` // unix ms
	Kind     string   `json:"kind"`
	Tags     []string `json:"tags,omitempty"`
	Image    string   `json:"image,omitempty"` // path relative to Dir
	Clip     string   `json:"clip,omitempty"`  // path relative to Dir
}

func (a *Alert) incomplete() bool { return len(a.Tags) == 0 || a.Image == "" || a.Clip == "" }

// Manager polls Wyze and owns the on-disk alert store.
type Manager struct {
	dir      string
	interval time.Duration
	keep     time.Duration
	lookBack time.Duration
	api      EventLister
	cameras  CameraSource
	http     *http.Client
	log      zerolog.Logger
	onNew    func(Alert)
	onDetect func(Alert, string)

	// Only the poll loop uses these.
	pace        time.Duration // interval, or longer after a rate limit
	fails       int           // failed polls in a row
	lastRefresh time.Time
	retryEvery  time.Duration

	mu     sync.RWMutex
	alerts []Alert // newest first
	seen   map[string]bool
	lastTS int64
	// media holds the events with files to download, by ID; tried holds the
	// files that a download was started for.
	media map[string]mediaJob
	tried map[string]bool

	wake   chan struct{} // media has work
	saveMu sync.Mutex
}

// mediaJob is an event whose files the alert does not have yet.
type mediaJob struct {
	ev    event
	isNew bool
}

// NewManager builds a Manager storing under dir (e.g. /media/alerts).
// lookBack is how long after an event the Manager asks for its missing parts;
// many events never get a clip or a tag, so there must be an end. 0 is off.
func NewManager(dir string, interval, keep, lookBack time.Duration, api EventLister, cams CameraSource, log zerolog.Logger) *Manager {
	m := &Manager{
		dir: dir, interval: interval, keep: keep, lookBack: lookBack, api: api, cameras: cams, log: log,
		http: &http.Client{Timeout: 60 * time.Second},
		pace: interval, retryEvery: retryEvery,
		seen: map[string]bool{}, media: map[string]mediaJob{}, tried: map[string]bool{},
		wake: make(chan struct{}, 1),
	}
	m.load()
	return m
}

// OnNew registers a callback fired for each new alert, after the download of
// its files.
func (m *Manager) OnNew(fn func(Alert)) { m.onNew = fn }

// OnDetect registers a callback fired as soon as Wyze lists a recent event:
// once for its kind and once for each tag. Wyze can change the kind or add a
// tag later, which fires it again with the new label. It must not block.
func (m *Manager) OnDetect(fn func(a Alert, label string)) { m.onDetect = fn }

// Dir is the storage root; Image/Clip paths are relative to it.
func (m *Manager) Dir() string { return m.dir }

// Enabled reports whether polling is on.
func (m *Manager) Enabled() bool { return m.interval > 0 }

// List returns stored alerts, newest first, optionally for one camera.
func (m *Manager) List(camera string, limit int) []Alert {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Alert, 0, len(m.alerts))
	for _, a := range m.alerts {
		if camera != "" && a.Camera != camera {
			continue
		}
		out = append(out, a)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// Run polls until ctx is cancelled. The downloads have their own loop, so that
// a large clip does not delay the next event.
func (m *Manager) Run(ctx context.Context) {
	if !m.Enabled() {
		m.log.Info().Msg("alerts disabled (ALERTS_INTERVAL=0)")
		return
	}
	m.log.Info().Dur("interval", m.interval).Dur("keep", m.keep).Str("dir", m.dir).Msg("alerts mirror started")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go safe.Loop(ctx, "alert media", m.runMedia)
	for {
		err := m.Poll(ctx)
		select {
		case m.wake <- struct{}{}:
		default:
		}
		m.prune()
		select {
		case <-ctx.Done():
			return
		case <-time.After(m.wait(err)):
		}
	}
}

func (m *Manager) runMedia(ctx context.Context) {
	if n := m.BackfillThumbnails(ctx); n > 0 {
		m.log.Info().Int("count", n).Msg("alert thumbnails created from clips")
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
			m.fetchMedia(ctx)
		}
	}
}

// wait is the time to the next poll after a poll that gave err. Errors in a
// row double it, and they are logged at 1, 2, 4, 8 and so on. A rate limit
// makes the poll slower until the bridge restarts.
func (m *Manager) wait(err error) time.Duration {
	if err == nil {
		if m.fails > 0 {
			m.log.Info().Int("failed", m.fails).Msg("alerts poll works again")
		}
		m.fails = 0
		return m.pace
	}
	m.fails++
	if m.fails&(m.fails-1) == 0 {
		m.log.Warn().Err(err).Int("failed", m.fails).Msg("alerts poll failed")
	}
	if _, ok := errors.AsType[*wyzeapi.RateLimitError](err); ok && m.fails == 1 && m.pace < slowPoll {
		m.pace = min(2*m.pace, slowPoll)
		m.log.Warn().Dur("interval", m.pace).Msg("Wyze rate limit; the alerts poll is slower now")
	}
	return max(m.pace, min(m.pace<<min(m.fails-1, 6), slowPoll))
}

// Poll asks for the missing parts of the stored alerts, then lists the events
// since the last one stored. It queues their files for fetchMedia.
func (m *Manager) Poll(ctx context.Context) error {
	cams := m.cameras()
	if len(cams) == 0 {
		return nil
	}
	byMAC := map[string]Camera{}
	macs := make([]string, 0, len(cams))
	for _, c := range cams {
		mac := strings.ToUpper(c.MAC)
		byMAC[mac] = c
		macs = append(macs, mac)
	}
	changed := m.refresh(byMAC)

	now := time.Now().UnixMilli()
	m.mu.RLock()
	begin := m.lastTS - listOverlap.Milliseconds()
	m.mu.RUnlock()
	if floor := now - int64(24*time.Hour/time.Millisecond); begin < floor {
		begin = floor // first run / long outage: last 24h only
	}

	// get_event_list returns up to pageSize events oldest-first; page forward.
	var err error
	for page := 0; page < 50 && begin < now && ctx.Err() == nil; page++ {
		var events []map[string]any
		if events, err = m.api.GetEventList(macs, begin, now); err != nil {
			break
		}
		maxTS := begin
		for _, raw := range events {
			ev, ok := parseEvent(raw)
			if !ok {
				continue
			}
			maxTS = max(maxTS, ev.ts)
			if cam, ok := byMAC[ev.mac]; ok && m.apply(cam, ev, false) {
				changed = true
			}
		}
		if len(events) < pageSize || maxTS <= begin {
			break
		}
		begin = maxTS + 1
	}
	if changed {
		return errors.Join(err, m.save())
	}
	return err
}

// refresh asks for the recent alerts that are incomplete. Wyze can add the
// tags and the clip after the event.
func (m *Manager) refresh(byMAC map[string]Camera) (changed bool) {
	if m.lookBack <= 0 || time.Since(m.lastRefresh) < m.retryEvery {
		return false
	}
	m.lastRefresh = time.Now()
	cutoff := time.Now().Add(-m.lookBack).UnixMilli()
	var ids []string
	m.mu.RLock()
	for _, a := range m.alerts {
		if a.Time >= cutoff && a.incomplete() {
			ids = append(ids, a.ID)
		}
	}
	m.mu.RUnlock()
	if len(ids) == 0 {
		return false
	}
	events, err := m.api.GetEventsByID(ids)
	if err != nil {
		m.log.Warn().Err(err).Msg("alerts refresh failed")
		return false
	}
	for _, raw := range events {
		ev, ok := parseEvent(raw)
		if !ok || !slices.Contains(ids, ev.id) {
			continue
		}
		if m.apply(byMAC[ev.mac], ev, true) {
			changed = true
		}
	}
	return changed
}

// apply stores a new event, or gives a stored alert the kind and the tags that
// Wyze added. It reports the new labels and queues the files that the alert
// does not have. A file that failed before is queued only with retry.
func (m *Manager) apply(cam Camera, ev event, retry bool) (changed bool) {
	kind := KindLabel(ev.value)
	var labels []string
	now := time.Now()

	m.mu.Lock()
	isNew := !m.seen[ev.id]
	i := slices.IndexFunc(m.alerts, func(a Alert) bool { return a.ID == ev.id })
	if !isNew && i < 0 {
		m.mu.Unlock()
		return false // pruned
	}
	var a Alert
	if isNew {
		a = Alert{ID: ev.id, Camera: cam.Name, Nickname: cam.Nickname, Time: ev.ts, Kind: kind}
		labels = append(labels, kind)
	} else if a = m.alerts[i]; isFirstKind(a.Kind) && !isFirstKind(kind) {
		a.Kind = kind
		labels = append(labels, kind)
	}
	a.Tags = slices.Clone(a.Tags) // List gave the old slice to others
	for _, t := range ev.tags {
		if l := TagLabel(t); l != "" && !slices.Contains(a.Tags, l) {
			a.Tags = append(a.Tags, l)
			labels = append(labels, l)
		}
	}
	if isNew {
		m.seen[ev.id] = true
		m.lastTS = max(m.lastTS, ev.ts)
		m.alerts = append(m.alerts, a)
		sort.SliceStable(m.alerts, func(i, j int) bool { return m.alerts[i].Time > m.alerts[j].Time })
	} else {
		m.alerts[i] = a
	}
	image := a.Image == "" && ev.image != "" && (retry || !m.tried[ev.id+"/image"])
	clip := a.Clip == "" && len(ev.clips) > 0 && (retry || !m.tried[ev.id+"/clip"])
	late := now.Sub(time.UnixMilli(ev.ts)) > m.lookBack
	if isNew || (image || clip) && !late {
		m.media[ev.id] = mediaJob{ev: ev, isNew: isNew || m.media[ev.id].isNew}
	}
	m.mu.Unlock()

	if len(labels) == 0 {
		return false
	}
	age := now.Sub(time.UnixMilli(ev.ts))
	msg := "alert updated"
	if isNew {
		msg = "alert stored"
	}
	m.log.Info().Str("cam", a.Camera).Str("kind", a.Kind).Strs("tags", a.Tags).Str("age", age.Round(time.Second).String()).Msg(msg)
	if m.onDetect != nil && age <= m.interval+reportAge {
		for _, l := range labels {
			if strings.HasPrefix(l, "event ") {
				l = "other"
			}
			m.onDetect(a, l)
		}
	}
	return true
}

// isFirstKind says whether Wyze can still change the kind: it lists a doorbell
// press as motion first.
func isFirstKind(kind string) bool {
	return kind == "motion" || kind == "sound" || strings.HasPrefix(kind, "event ")
}

// fetchMedia downloads the files of the queued events.
func (m *Manager) fetchMedia(ctx context.Context) {
	m.mu.Lock()
	jobs := make([]mediaJob, 0, len(m.media))
	for id, j := range m.media {
		jobs = append(jobs, j)
		if j.ev.image != "" {
			m.tried[id+"/image"] = true
		}
		if len(j.ev.clips) > 0 {
			m.tried[id+"/clip"] = true
		}
	}
	clear(m.media)
	m.mu.Unlock()
	slices.SortFunc(jobs, func(a, b mediaJob) int { return cmp.Compare(a.ev.ts, b.ev.ts) })

	for _, j := range jobs {
		if ctx.Err() != nil {
			return
		}
		a, ok := m.get(j.ev.id)
		if !ok {
			continue
		}
		if m.fill(ctx, &a, j.ev) {
			a = m.setFiles(a)
			m.log.Info().Str("cam", a.Camera).Str("kind", a.Kind).Bool("image", a.Image != "").Bool("clip", a.Clip != "").Msg("alert files stored")
			if err := m.save(); err != nil {
				m.log.Warn().Err(err).Msg("alerts index save failed")
			}
		}
		if j.isNew && m.onNew != nil {
			m.onNew(a)
		}
	}
}

func (m *Manager) get(id string) (Alert, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	i := slices.IndexFunc(m.alerts, func(a Alert) bool { return a.ID == id })
	if i < 0 {
		return Alert{}, false
	}
	return m.alerts[i], true
}

// setFiles stores the files of a and returns the alert as it is now.
func (m *Manager) setFiles(a Alert) Alert {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := slices.IndexFunc(m.alerts, func(s Alert) bool { return s.ID == a.ID })
	if i < 0 {
		return a
	}
	m.alerts[i].Image, m.alerts[i].Clip = a.Image, a.Clip
	return m.alerts[i]
}

type event struct {
	id, mac string
	ts      int64
	value   int
	tags    []int
	image   string
	clips   []string
}

func parseEvent(raw map[string]any) (event, bool) {
	var ev event
	ev.id, _ = raw["event_id"].(string)
	ev.mac, _ = raw["device_id"].(string)
	ev.mac = strings.ToUpper(ev.mac)
	ev.ts = int64(num(raw["event_ts"]))
	ev.value = int(num(raw["event_value"]))
	if tl, ok := raw["tag_list"].([]any); ok {
		for _, t := range tl {
			ev.tags = append(ev.tags, int(num(t)))
		}
	}
	if fl, ok := raw["file_list"].([]any); ok {
		for _, f := range fl {
			fm, ok := f.(map[string]any)
			if !ok {
				continue
			}
			u, _ := fm["url"].(string)
			if u == "" {
				continue
			}
			if int(num(fm["type"])) == 1 {
				if ev.image == "" {
					ev.image = u
				}
			} else {
				ev.clips = append(ev.clips, u)
			}
			if ev.mac == "" {
				ev.mac = macFromURL(u)
			}
		}
	}
	if ev.id == "" {
		ev.id = fmt.Sprintf("%s_%d", ev.mac, ev.ts)
	}
	return ev, ev.ts > 0 && ev.mac != ""
}

func num(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case string:
		f, _ := strconv.ParseFloat(t, 64)
		return f
	case json.Number:
		f, _ := t.Float64()
		return f
	}
	return 0
}

// macFromURL extracts the MAC from .../resource/<MAC>/<date>/...
func macFromURL(u string) string {
	_, rest, ok := strings.Cut(u, "/resource/")
	if !ok {
		return ""
	}
	mac, _, _ := strings.Cut(rest, "/")
	return strings.ToUpper(mac)
}

// KindLabel maps event_value to a display label. 1 and 2 match the Wyze
// app's "Motion detected" / "Sound detected"; 13 is what HL_PAN3 reports
// for its cloud-recorded (clip) events, shown by the app as motion. 11 is a
// recording that a Wyze rule started, not a detection.
func KindLabel(v int) string {
	switch v {
	case 1, 6, 7, 13:
		return "motion"
	case 2:
		return "sound"
	case 4:
		return "smoke"
	case 5:
		return "co"
	case 10:
		return "doorbell"
	case 11:
		return "automation"
	default:
		return "event " + strconv.Itoa(v)
	}
}

// TagLabel maps Wyze AI tags.
func TagLabel(t int) string {
	switch t {
	case 101:
		return "person"
	case 102:
		return "vehicle"
	case 103:
		return "pet"
	case 104:
		return "package"
	default:
		return ""
	}
}

// fill downloads the snapshot and the clip that the alert does not have yet,
// and reports if there were any.
func (m *Manager) fill(ctx context.Context, a *Alert, ev event) (changed bool) {
	t := time.UnixMilli(ev.ts)
	stem := filepath.Join(a.Camera, t.Format("2006-01-02"), t.Format("150405")+"_"+strings.ReplaceAll(a.Kind, "/", "-"))
	if a.Image == "" && ev.image != "" {
		if err := m.download(ctx, ev.image, stem+".jpg", "image/"); err == nil {
			a.Image, changed = stem+".jpg", true
		} else {
			m.log.Debug().Err(err).Str("cam", a.Camera).Msg("alert snapshot download failed")
		}
	}
	if a.Clip == "" {
		for _, u := range ev.clips { // several variants; first that downloads wins
			if err := m.download(ctx, u, stem+".mp4", "video/"); err == nil {
				a.Clip, changed = stem+".mp4", true
				break
			} else {
				m.log.Debug().Err(err).Str("cam", a.Camera).Msg("alert clip download failed")
			}
		}
	}
	if a.Image == "" && a.Clip != "" {
		// Some HL_PAN3 events ship only a clip; use its first frame.
		p := strings.TrimSuffix(a.Clip, ".mp4") + ".jpg"
		if err := frameFromClip(ctx, filepath.Join(m.dir, a.Clip), filepath.Join(m.dir, p)); err == nil {
			a.Image, changed = p, true
		} else {
			m.log.Debug().Err(err).Str("cam", a.Camera).Msg("alert thumbnail from clip failed")
		}
	}
	return changed
}

func (m *Manager) download(ctx context.Context, url, rel, wantType string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", mediaUserAgent)
	resp, err := m.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body := bufio.NewReader(io.LimitReader(resp.Body, 100<<20))
	head, _ := body.Peek(512)
	if ct := mediaType(resp.Header.Get("Content-Type"), head); !strings.HasPrefix(ct, wantType) {
		return fmt.Errorf("unexpected content-type %q", ct)
	}
	full := filepath.Join(m.dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp := full + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, full)
}

// mediaType is the type of a download. Wyze sends some media with a generic
// Content-Type; the first bytes then give the type.
func mediaType(header string, head []byte) string {
	ct, _, _ := strings.Cut(header, ";")
	switch ct = strings.ToLower(strings.TrimSpace(ct)); ct {
	case "", "application/octet-stream", "binary/octet-stream":
	default:
		return ct
	}
	// DetectContentType knows only some of the MP4 brands.
	if len(head) >= 8 && string(head[4:8]) == "ftyp" {
		return "video/mp4"
	}
	return http.DetectContentType(head)
}

func (m *Manager) indexPath() string { return filepath.Join(m.dir, "index.json") }

func (m *Manager) load() {
	b, err := os.ReadFile(m.indexPath())
	if err != nil {
		return
	}
	var list []Alert
	if json.Unmarshal(b, &list) != nil {
		return
	}
	m.alerts = list
	for i, a := range list {
		// The value can have a name now that it did not have when it was stored.
		if n, ok := strings.CutPrefix(a.Kind, "event "); ok {
			if v, err := strconv.Atoi(n); err == nil {
				list[i].Kind = KindLabel(v)
			}
		}
		m.seen[a.ID] = true
		if a.Time > m.lastTS {
			m.lastTS = a.Time
		}
	}
}

func (m *Manager) save() error {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.mu.RLock()
	b, err := json.Marshal(m.alerts)
	m.mu.RUnlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return err
	}
	tmp := m.indexPath() + ".part"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, m.indexPath())
}

// prune drops alerts (and their files) older than keep.
func (m *Manager) prune() {
	if m.keep <= 0 {
		return
	}
	cutoff := time.Now().Add(-m.keep).UnixMilli()
	m.mu.Lock()
	kept := m.alerts[:0]
	var drop []Alert
	for _, a := range m.alerts {
		if a.Time < cutoff {
			drop = append(drop, a)
			delete(m.tried, a.ID+"/image")
			delete(m.tried, a.ID+"/clip")
		} else {
			kept = append(kept, a)
		}
	}
	m.alerts = kept
	m.mu.Unlock()
	if len(drop) == 0 {
		return
	}
	for _, a := range drop {
		for _, p := range []string{a.Image, a.Clip} {
			if p != "" {
				os.Remove(filepath.Join(m.dir, p))
			}
		}
	}
	// remove now-empty day directories
	filepath.Walk(m.dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.IsDir() && p != m.dir {
			os.Remove(p) // fails harmlessly unless empty
		}
		return nil
	})
	if err := m.save(); err != nil {
		m.log.Warn().Err(err).Msg("alerts index save failed")
	}
	m.log.Info().Int("removed", len(drop)).Msg("alerts pruned")
}

// frameFromClip writes a JPEG of the clip's first second.
func frameFromClip(ctx context.Context, clip, out string) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-ss", "0.5", "-i", clip, "-frames:v", "1", "-q:v", "4", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(b)))
	}
	return nil
}

// BackfillThumbnails creates snapshots for stored alerts that only have a clip.
func (m *Manager) BackfillThumbnails(ctx context.Context) int {
	n := 0
	for _, a := range m.List("", 0) {
		if a.Image != "" || a.Clip == "" {
			continue
		}
		p := strings.TrimSuffix(a.Clip, ".mp4") + ".jpg"
		if frameFromClip(ctx, filepath.Join(m.dir, a.Clip), filepath.Join(m.dir, p)) == nil {
			a.Image = p
			m.setFiles(a)
			n++
		}
	}
	if n > 0 {
		m.save()
	}
	return n
}
