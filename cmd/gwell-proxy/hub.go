package main

import (
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// loopPanicDelay is the wait before a session loop that panicked runs
// again.
var loopPanicDelay = 5 * time.Second

// sessionLoop runs a camera's P2P sessions until stop closes. Each P2P
// session writes its media bytes to a new writer from newSink. A value
// on wake ends the wait before the next session.
type sessionLoop func(cameraID string, newSink func() io.Writer, stop, wake <-chan struct{})

// hub is one camera's stream: the readers and the P2P session loop that
// feeds them. The loop runs while the hub has readers, and for linger
// after the last one leaves.
type hub struct {
	id     string
	loop   sessionLoop
	linger time.Duration
	now    func() time.Time
	stats  *camStats
	wake   chan struct{}

	mu      sync.Mutex
	readers map[*reader]struct{}
	stop    chan struct{} // nil when no loop is wanted
	done    chan struct{} // closes when the last loop returned
	gen     int           // counts linger timers; a stale one does nothing
	timer   *time.Timer
	ending  bool // the camera was stopped: no linger after the last reader
}

// reader is one HTTP response. frames has a backlog; a reader that
// falls behind skips to the next key frame.
type reader struct {
	frames  chan frame
	needKey bool // guarded by hub.mu
}

// readerBacklog is about 4 s of video and sound.
const readerBacklog = 150

func newHub(id string, loop sessionLoop, linger time.Duration) *hub {
	return &hub{
		id:      id,
		loop:    loop,
		linger:  linger,
		now:     time.Now,
		stats:   statsFor(id),
		wake:    make(chan struct{}),
		readers: map[*reader]struct{}{},
	}
}

// reconnect ends the loop's wait before the next session. It does
// nothing at any other time.
func (h *hub) reconnect() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// attach adds a reader and starts the session loop if none runs.
func (h *hub) attach() *reader {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := &reader{frames: make(chan frame, readerBacklog), needKey: true}
	h.readers[r] = struct{}{}
	h.ending = false
	h.gen++
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	if h.stop == nil {
		h.startLocked()
	}
	return r
}

// detach removes a reader. The last one starts the linger timer, or ends the
// session of a stopped camera.
func (h *hub) detach(r *reader) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.readers, r)
	if len(h.readers) > 0 || h.stop == nil {
		return
	}
	if h.ending {
		h.endLocked()
		return
	}
	h.gen++
	gen := h.gen
	h.timer = time.AfterFunc(h.linger, func() {
		defer safe.Recover(safe.Name{h.id, "linger"})
		h.expire(gen)
	})
}

func (h *hub) expire(gen int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if gen != h.gen || len(h.readers) > 0 || h.stop == nil {
		return
	}
	log.Printf("[%s] no reader for %s, stopping the session", h.id, h.linger)
	h.stopLocked()
}

// end stops the session with no linger, as soon as the last reader leaves.
func (h *hub) end() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ending = true
	if len(h.readers) == 0 && h.stop != nil {
		h.endLocked()
	}
}

func (h *hub) endLocked() {
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	log.Printf("[%s] camera stopped, stopping the session", h.id)
	h.stopLocked()
}

// shutdown stops the loop and waits for it to return.
func (h *hub) shutdown() {
	h.mu.Lock()
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	if h.stop != nil {
		h.stopLocked()
	}
	done := h.done
	h.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (h *hub) startLocked() {
	stop := make(chan struct{})
	prev, done := h.done, make(chan struct{})
	h.stop, h.done = stop, done
	h.stats.setActive(h.now())
	clock := newMediaClock(h.now)
	newSink := func() io.Writer { return newSessionWriter(h.id, clock, h.publish) }
	safe.Go(safe.Name{h.id, "hub"}, func() {
		defer close(done)
		if prev != nil {
			<-prev // never two sessions for one camera
		}
		for {
			select {
			case <-stop:
				return
			default:
			}
			if !safe.Call(safe.Name{h.id, "session loop"}, func() { h.loop(h.id, newSink, stop, h.wake) }) {
				return
			}
			select {
			case <-stop:
				return
			case <-time.After(loopPanicDelay):
			}
		}
	})
}

func (h *hub) stopLocked() {
	close(h.stop)
	h.stop = nil
	h.stats.setActive(time.Time{})
}

// publish gives a frame to every reader.
func (h *hub) publish(f frame) {
	if !f.audio {
		h.stats.lastVideo.Store(h.now().UnixNano())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for r := range h.readers {
		if r.needKey && !f.key {
			continue
		}
		select {
		case r.frames <- f:
			r.needKey = false
		default:
			r.needKey = true
		}
	}
}

// proxy serves GET /stream/<cameraID>.
type proxy struct {
	client        cameraLister
	loop          sessionLoop
	linger        time.Duration
	readerTimeout time.Duration
	// ctl serves /control when set, and ptz the moves.
	ctl *controlBroker
	ptz *ptzControl

	mu   sync.Mutex
	hubs map[string]*hub
}

type cameraLister interface {
	GetCameraList() ([]string, error)
}

// tableEvery is how often a waiting reader gets the tables again:
// go2rtc ends a read that gets no bytes for 5 s.
const tableEvery = 500 * time.Millisecond

// writeTimeout ends a response whose reader stopped reading.
const writeTimeout = 10 * time.Second

var cameraIDPattern = regexp.MustCompile(`^[0-9A-Z_]{1,64}$`)

func (p *proxy) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /stream/{cam}", p.serveStream)
	mux.HandleFunc("POST /stream/{cam}/reconnect", p.reconnect)
	mux.HandleFunc("POST /stream/{cam}/stop", p.stop)
	if p.ctl != nil {
		p.controlRoutes(mux)
	}
	return safe.Handler("http", mux)
}

func (p *proxy) hub(id string) *hub {
	p.mu.Lock()
	defer p.mu.Unlock()
	h, ok := p.hubs[id]
	if !ok {
		h = newHub(id, p.loop, p.linger)
		p.hubs[id] = h
	}
	return h
}

// shutdown stops every session loop.
func (p *proxy) shutdown() {
	p.mu.Lock()
	hubs := make([]*hub, 0, len(p.hubs))
	for _, h := range p.hubs {
		hubs = append(hubs, h)
	}
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, h := range hubs {
		wg.Go(h.shutdown)
	}
	wg.Wait()
}

func (p *proxy) known(id string) (bool, error) {
	ids, err := p.client.GetCameraList()
	if err != nil {
		return false, err
	}
	for _, have := range ids {
		if strings.EqualFold(have, id) {
			return true, nil
		}
	}
	return false, nil
}

// reconnect serves POST /stream/<cameraID>/reconnect.
func (p *proxy) reconnect(w http.ResponseWriter, r *http.Request) {
	p.tell(w, r, (*hub).reconnect)
}

// stop serves POST /stream/<cameraID>/stop. go2rtc closes the readers itself
// when the bridge deletes the stream.
func (p *proxy) stop(w http.ResponseWriter, r *http.Request) {
	p.tell(w, r, (*hub).end)
}

// tell calls do on the hub of a request. A camera that has no hub has no
// session, so that is no error.
func (p *proxy) tell(w http.ResponseWriter, r *http.Request, do func(*hub)) {
	id := strings.ToUpper(r.PathValue("cam"))
	if !cameraIDPattern.MatchString(id) {
		http.Error(w, "bad camera id", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	h := p.hubs[id]
	p.mu.Unlock()
	if h != nil {
		do(h)
	}
	w.WriteHeader(http.StatusNoContent)
}

// serveStream serves GET /stream/<cameraID>. The PMT comes with the first key
// frame, because go2rtc reads the list of streams only once and the camera says
// at the start of a session if it has sound. ?audio=false leaves the sound out.
func (p *proxy) serveStream(w http.ResponseWriter, r *http.Request) {
	id := strings.ToUpper(r.PathValue("cam"))
	if !cameraIDPattern.MatchString(id) {
		http.Error(w, "bad camera id", http.StatusBadRequest)
		return
	}
	switch ok, err := p.known(id); {
	case err != nil:
		log.Printf("[%s] camera list: %v", id, err)
		http.Error(w, "camera list: "+err.Error(), http.StatusBadGateway)
		return
	case !ok:
		http.Error(w, "no Gwell camera "+id, http.StatusNotFound)
		return
	}

	h := p.hub(id)
	rd := h.attach()
	defer h.detach(rd)
	log.Printf("[%s] reader %s attached", id, r.RemoteAddr)
	defer log.Printf("[%s] reader %s left", id, r.RemoteAddr)

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	mux := newTSMuxer(w)
	send := func(write func() error) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
		if err := write(); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	tables := mux.WritePAT
	if !send(tables) {
		return
	}
	wantAudio := r.URL.Query().Get("audio") != "false"
	started := false

	tick := time.NewTicker(tableEvery)
	defer tick.Stop()
	last := time.Now()
	for {
		select {
		case <-r.Context().Done():
			return
		case f := <-rd.frames:
			if f.audio {
				if mux.audio.on() && !send(func() error { return mux.WriteAudio(f.data, f.pts) }) {
					return
				}
				continue
			}
			if !started {
				started, tables = true, mux.WriteTables
				if wantAudio {
					mux.audio = f.sound
				}
			}
			ok := send(func() error {
				if f.key {
					if err := mux.WriteTables(); err != nil {
						return err
					}
				}
				return mux.WriteFrame(f.data, f.pts, f.key)
			})
			if !ok {
				return
			}
			last = time.Now()
		case now := <-tick.C:
			idle := now.Sub(last)
			if idle > p.readerTimeout {
				log.Printf("[%s] no video for %s, ending reader %s", id, p.readerTimeout, r.RemoteAddr)
				return
			}
			if idle >= tableEvery && !send(tables) {
				return
			}
		}
	}
}
