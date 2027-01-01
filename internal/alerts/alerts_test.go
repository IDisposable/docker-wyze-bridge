package alerts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

type fakeAPI struct {
	events []map[string]any
	calls  int
	asked  []string // the IDs of the last GetEventsByID
}

func (f *fakeAPI) GetEventsByID(ids []string) ([]map[string]any, error) {
	f.asked = ids
	var out []map[string]any
	for _, e := range f.events {
		if slices.Contains(ids, e["event_id"].(string)) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *fakeAPI) GetEventList(macs []string, begin, end int64) ([]map[string]any, error) {
	f.calls++
	var out []map[string]any
	for _, e := range f.events {
		ts := int64(e["event_ts"].(float64))
		if ts >= begin && ts <= end {
			out = append(out, e)
		}
	}
	return out, nil
}

// pollAll does what one round of the two loops does, and always asks for the
// incomplete alerts.
func pollAll(m *Manager) error {
	m.retryEvery = 0
	err := m.Poll(context.Background())
	m.fetchMedia(context.Background())
	return err
}

func media(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != mediaUserAgent || r.Header.Get("Authorization") != "" {
			w.WriteHeader(401)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, ".jpg"):
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write([]byte{0xff, 0xd8, 0xff})
		case strings.Contains(r.URL.Path, "missing"):
			w.WriteHeader(404)
		default:
			w.Header().Set("Content-Type", "video/mp4")
			w.Write([]byte("mp4"))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func ev(base string, mac string, ts int64, value string, files ...map[string]any) map[string]any {
	fl := []any{}
	for _, f := range files {
		fl = append(fl, f)
	}
	return map[string]any{"event_id": mac + value + time.UnixMilli(ts).Format("150405"), "device_id": mac,
		"event_ts": float64(ts), "event_value": value, "tag_list": []any{float64(101)}, "file_list": fl}
}

func file(base, path string, typ float64) map[string]any {
	return map[string]any{"type": typ, "url": base + "/resource/" + path + "?st=x"}
}

func TestPollStoresImageAndClip(t *testing.T) {
	srv := media(t)
	now := time.Now().UnixMilli()
	api := &fakeAPI{events: []map[string]any{
		ev(srv.URL, "AABB", now-60000, "1", file(srv.URL, "AABB/a.jpg", 1)),
		ev(srv.URL, "CCDD", now-30000, "13", file(srv.URL, "CCDD/b.jpg", 1), file(srv.URL, "CCDD/missing.mp4", 2), file(srv.URL, "CCDD/b.mp4", 3)),
		ev(srv.URL, "EEFF", now-20000, "2", file(srv.URL, "EEFF/x.jpg", 1)), // unknown camera
	}}
	dir := t.TempDir()
	cams := func() []Camera {
		return []Camera{{Name: "porch", Nickname: "Porch", MAC: "aabb"}, {Name: "living", Nickname: "Living", MAC: "CCDD"}}
	}
	m := NewManager(dir, time.Minute, 0, 10*time.Minute, api, cams, zerolog.Nop())
	if err := pollAll(m); err != nil {
		t.Fatal(err)
	}
	list := m.List("", 0)
	if len(list) != 2 {
		t.Fatalf("alerts = %+v", list)
	}
	if list[0].Camera != "living" || list[0].Kind != "motion" || list[0].Clip == "" || list[0].Image == "" {
		t.Errorf("newest = %+v", list[0])
	}
	if list[1].Camera != "porch" || list[1].Clip != "" || len(list[1].Tags) != 1 || list[1].Tags[0] != "person" {
		t.Errorf("older = %+v", list[1])
	}
	for _, a := range list {
		if _, err := os.Stat(filepath.Join(dir, a.Image)); err != nil {
			t.Errorf("image missing: %v", err)
		}
	}
	if got := m.List("porch", 0); len(got) != 1 {
		t.Errorf("filter = %d", len(got))
	}

	// Second poll: nothing new; reload from disk keeps the index.
	pollAll(m)
	if len(m.List("", 0)) != 2 {
		t.Error("duplicate alerts after re-poll")
	}
	m2 := NewManager(dir, time.Minute, 0, 10*time.Minute, api, cams, zerolog.Nop())
	if len(m2.List("", 0)) != 2 {
		t.Error("index not reloaded")
	}
}

// Wyze can add the tags and the clip after the event, and a file can fail to
// download at first.
func TestPollCompletesAlerts(t *testing.T) {
	srv := media(t)
	ago := func(d time.Duration) int64 { return time.Now().Add(-d).UnixMilli() }
	late := ev(srv.URL, "AABB", ago(5*time.Minute), "1", file(srv.URL, "AABB/a.jpg", 1), file(srv.URL, "AABB/missing.mp4", 2))
	late["tag_list"] = []any{}
	old := ev(srv.URL, "AABB", ago(11*time.Minute), "1", file(srv.URL, "AABB/b.jpg", 1))
	full := ev(srv.URL, "AABB", ago(2*time.Minute), "1", file(srv.URL, "AABB/c.jpg", 1), file(srv.URL, "AABB/c.mp4", 2))
	api := &fakeAPI{events: []map[string]any{old, late, full}}
	dir := t.TempDir()
	cams := func() []Camera { return []Camera{{Name: "porch", MAC: "AABB"}} }
	m := NewManager(dir, time.Minute, 0, 10*time.Minute, api, cams, zerolog.Nop())
	fired := 0
	m.OnNew(func(Alert) { fired++ })
	poll := func() Alert {
		t.Helper()
		if err := pollAll(m); err != nil {
			t.Fatal(err)
		}
		list := NewManager(dir, time.Minute, 0, 10*time.Minute, api, cams, zerolog.Nop()).List("", 0)
		if len(list) != 3 {
			t.Fatalf("alerts = %+v", list)
		}
		return list[1]
	}
	if a := poll(); a.Image == "" || a.Clip != "" || len(a.Tags) != 0 {
		t.Fatalf("first poll = %+v", a)
	}
	late["tag_list"] = []any{float64(101), float64(103)}
	late["file_list"] = []any{file(srv.URL, "AABB/a.mp4", 2)}
	a := poll()
	if !slices.Equal(api.asked, []string{a.ID}) {
		t.Errorf("asked for %v, want only the recent incomplete alert %s", api.asked, a.ID)
	}
	if a.Image == "" || a.Clip == "" || !slices.Equal(a.Tags, []string{"person", "pet"}) {
		t.Errorf("second poll = %+v", a)
	}
	if _, err := os.Stat(filepath.Join(dir, a.Clip)); err != nil {
		t.Error(err)
	}
	api.asked = nil
	poll()
	if api.asked != nil {
		t.Errorf("asked for %v again", api.asked)
	}
	if fired != 3 {
		t.Errorf("OnNew fired %d times, want 3", fired)
	}
}

func TestPollKeepsStoredTags(t *testing.T) {
	srv := media(t)
	e := ev(srv.URL, "AABB", time.Now().UnixMilli()-20000, "1", file(srv.URL, "AABB/a.jpg", 1))
	api := &fakeAPI{events: []map[string]any{e}}
	m := NewManager(t.TempDir(), time.Minute, 0, 10*time.Minute, api, func() []Camera { return []Camera{{Name: "porch", MAC: "AABB"}} }, zerolog.Nop())
	for _, tags := range [][]any{{float64(101)}, {float64(103)}, {}} {
		e["tag_list"] = tags
		if err := pollAll(m); err != nil {
			t.Fatal(err)
		}
	}
	if l := m.List("", 0); len(l) != 1 || !slices.Equal(l[0].Tags, []string{"person", "pet"}) {
		t.Errorf("alerts = %+v, want one with both tags", l)
	}
}

// An event can come into the list after a newer event of another camera.
func TestPollStoresEventListedLate(t *testing.T) {
	srv := media(t)
	now := time.Now().UnixMilli()
	newer := ev(srv.URL, "CCDD", now-10000, "1", file(srv.URL, "CCDD/b.jpg", 1))
	api := &fakeAPI{events: []map[string]any{newer}}
	cams := func() []Camera { return []Camera{{Name: "porch", MAC: "AABB"}, {Name: "living", MAC: "CCDD"}} }
	m := NewManager(t.TempDir(), time.Minute, 0, 0, api, cams, zerolog.Nop())
	for range 2 {
		if err := pollAll(m); err != nil {
			t.Fatal(err)
		}
		api.events = []map[string]any{ev(srv.URL, "AABB", now-25000, "1", file(srv.URL, "AABB/a.jpg", 1)), newer}
	}
	if l := m.List("", 0); len(l) != 2 || l[0].Camera != "living" || l[1].Camera != "porch" {
		t.Errorf("alerts = %+v, want living and porch", l)
	}
}

func TestPollLookBackOff(t *testing.T) {
	srv := media(t)
	api := &fakeAPI{events: []map[string]any{
		ev(srv.URL, "AABB", time.Now().UnixMilli()-1000, "1", file(srv.URL, "AABB/a.jpg", 1)),
	}}
	m := NewManager(t.TempDir(), time.Minute, 0, 0, api, func() []Camera { return []Camera{{Name: "porch", MAC: "AABB"}} }, zerolog.Nop())
	for range 2 {
		if err := pollAll(m); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.List("", 0)) != 1 || api.asked != nil {
		t.Errorf("alerts = %v, asked for %v, want no question by ID", m.List("", 0), api.asked)
	}
}

func TestPruneRemovesOldAlerts(t *testing.T) {
	srv := media(t)
	now := time.Now()
	api := &fakeAPI{events: []map[string]any{
		ev(srv.URL, "AABB", now.Add(-3*time.Hour).UnixMilli(), "1", file(srv.URL, "AABB/old.jpg", 1)),
		ev(srv.URL, "AABB", now.Add(-time.Minute).UnixMilli(), "2", file(srv.URL, "AABB/new.jpg", 1)),
	}}
	dir := t.TempDir()
	m := NewManager(dir, time.Minute, 2*time.Hour, 0, api, func() []Camera { return []Camera{{Name: "porch", MAC: "AABB"}} }, zerolog.Nop())
	pollAll(m)
	old := m.List("", 0)[1]
	m.prune()
	if got := m.List("", 0); len(got) != 1 || got[0].Kind != "sound" {
		t.Fatalf("after prune = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, old.Image)); !os.IsNotExist(err) {
		t.Error("old image not deleted")
	}
}

func TestLabels(t *testing.T) {
	if KindLabel(1) != "motion" || KindLabel(2) != "sound" || KindLabel(13) != "motion" || KindLabel(99) != "event 99" ||
		KindLabel(10) != "doorbell" || KindLabel(11) != "automation" {
		t.Error("kind labels")
	}
	if TagLabel(101) != "person" || TagLabel(102) != "vehicle" || TagLabel(5) != "" {
		t.Error("tag labels")
	}
	if macFromURL("https://x/resource/d03f27/2026/a.jpg") != "D03F27" {
		t.Error("macFromURL")
	}
}

func TestMediaType(t *testing.T) {
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0x10, 'J', 'F', 'I', 'F'}
	mp4 := []byte("\x00\x00\x00\x1cftypiso5\x00\x00\x02\x00")
	for _, tc := range []struct {
		header string
		head   []byte
		want   string
	}{
		{"image/jpeg", nil, "image/jpeg"},
		{"Image/JPEG; q=1", nil, "image/jpeg"},
		{"application/octet-stream", jpeg, "image/jpeg"},
		{"binary/octet-stream", mp4, "video/mp4"},
		{"", mp4, "video/mp4"},
		{"application/json", jpeg, "application/json"},
		{"application/octet-stream", []byte(`{"code":1}`), "text/plain; charset=utf-8"},
		{"application/octet-stream", nil, "text/plain; charset=utf-8"},
	} {
		if got := mediaType(tc.header, tc.head); got != tc.want {
			t.Errorf("mediaType(%q, %q) = %q, want %q", tc.header, tc.head, got, tc.want)
		}
	}
}

func TestDownloadGenericContentType(t *testing.T) {
	body := append([]byte{0xff, 0xd8, 0xff, 0xe0}, bytes.Repeat([]byte("x"), 5000)...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(body)
	}))
	defer srv.Close()
	dir := t.TempDir()
	m := NewManager(dir, time.Minute, 0, 0, &fakeAPI{}, func() []Camera { return nil }, zerolog.Nop())
	if err := m.download(context.Background(), srv.URL, "a.jpg", "image/"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "a.jpg")); err != nil || !bytes.Equal(got, body) {
		t.Errorf("file = %d bytes, %v, want %d", len(got), err, len(body))
	}
	if err := m.download(context.Background(), srv.URL, "a.mp4", "video/"); err == nil {
		t.Error("a picture was accepted as a clip")
	}
}

// An alert stored under a number gets the name that the number has now.
func TestLoadNamesStoredKinds(t *testing.T) {
	dir := t.TempDir()
	idx := `[{"id":"a","kind":"event 11"},{"id":"b","kind":"event 99"},{"id":"c","kind":"sound"}]`
	if err := os.WriteFile(filepath.Join(dir, "index.json"), []byte(idx), 0o644); err != nil {
		t.Fatal(err)
	}
	list := NewManager(dir, time.Minute, 0, 0, &fakeAPI{}, nil, zerolog.Nop()).List("", 0)
	if len(list) != 3 || list[0].Kind != "automation" || list[1].Kind != "event 99" || list[2].Kind != "sound" {
		t.Errorf("alerts = %+v", list)
	}
}

// Wyze lists a doorbell press as motion first, and adds tags later.
func TestPollReportsLabelsOnce(t *testing.T) {
	now := time.Now().UnixMilli()
	e := ev("", "AABB", now-5000, "1")
	e["tag_list"] = []any{}
	old := ev("", "AABB", now-10*60000, "1")
	api := &fakeAPI{events: []map[string]any{old, e}}
	m := NewManager(t.TempDir(), 5*time.Second, 0, 0, api, func() []Camera { return []Camera{{Name: "porch", MAC: "AABB"}} }, zerolog.Nop())
	var got []string
	m.OnDetect(func(a Alert, label string) { got = append(got, a.Camera+" "+label) })
	for _, step := range []struct {
		value string
		tags  []any
		want  []string
	}{
		{"1", nil, []string{"porch motion"}}, // old is not reported
		{"1", nil, nil},
		{"10", []any{float64(101)}, []string{"porch doorbell", "porch person"}},
		{"1", []any{float64(101)}, nil}, // the kind does not go back
	} {
		got, e["event_value"] = nil, step.value
		if step.tags != nil {
			e["tag_list"] = step.tags
		}
		if err := pollAll(m); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, step.want) {
			t.Errorf("value %s: reported %v, want %v", step.value, got, step.want)
		}
	}
	if l := m.List("", 0); len(l) != 2 || l[0].Kind != "doorbell" {
		t.Errorf("alerts = %+v, want the newest as doorbell", l)
	}
}

// A file that fails is not asked for at each poll.
func TestPollTriesFailedFileOnce(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits++; w.WriteHeader(404) }))
	defer srv.Close()
	api := &fakeAPI{events: []map[string]any{ev(srv.URL, "AABB", time.Now().UnixMilli()-5000, "1", file(srv.URL, "AABB/a.jpg", 1))}}
	m := NewManager(t.TempDir(), 5*time.Second, 0, 10*time.Minute, api, func() []Camera { return []Camera{{Name: "porch", MAC: "AABB"}} }, zerolog.Nop())
	for range 3 {
		if err := m.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		m.fetchMedia(context.Background())
	}
	if hits != 1 {
		t.Errorf("%d downloads in 3 polls, want 1", hits)
	}
}

func TestWaitAfterErrors(t *testing.T) {
	m := NewManager(t.TempDir(), 5*time.Second, 0, 0, &fakeAPI{}, nil, zerolog.Nop())
	bad := errors.New("down")
	limit := fmt.Errorf("get_event_list: %w", &wyzeapi.RateLimitError{})
	for i, step := range []struct {
		err  error
		want time.Duration
	}{
		{nil, 5 * time.Second}, {bad, 5 * time.Second}, {bad, 10 * time.Second}, {bad, 20 * time.Second}, {bad, 40 * time.Second},
		{bad, time.Minute}, {nil, 5 * time.Second}, {limit, 10 * time.Second}, {limit, 20 * time.Second}, {nil, 10 * time.Second},
	} {
		if got := m.wait(step.err); got != step.want {
			t.Errorf("step %d: wait %s, want %s", i, got, step.want)
		}
	}
	slow := NewManager(t.TempDir(), 5*time.Minute, 0, 0, &fakeAPI{}, nil, zerolog.Nop())
	if got := slow.wait(limit); got != 5*time.Minute {
		t.Errorf("slow poll waits %s after a rate limit, want 5m", got)
	}
}

// A slow download does not hold back the next event.
func TestRunReportsDuringDownload(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte{0xff, 0xd8, 0xff})
	}))
	defer srv.Close()
	now := time.Now().UnixMilli()
	api := &fakeAPI{events: []map[string]any{ev(srv.URL, "AABB", now-2000, "1", file(srv.URL, "AABB/a.jpg", 1))}}
	polls := 0
	cams := func() []Camera { // runs in the poll loop
		if polls++; polls == 3 {
			api.events = append(api.events, ev(srv.URL, "AABB", now-1000, "2"))
		}
		return []Camera{{Name: "porch", MAC: "AABB"}}
	}
	m := NewManager(t.TempDir(), 10*time.Millisecond, 0, time.Minute, api, cams, zerolog.Nop())
	detected, stored := make(chan string, 9), make(chan Alert, 9)
	m.OnDetect(func(_ Alert, label string) { detected <- label })
	m.OnNew(func(a Alert) { stored <- a })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	for _, want := range []string{"motion", "person", "sound", "person"} {
		select {
		case got := <-detected:
			if got != want {
				t.Errorf("detected %s, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s while a download runs", want)
		}
	}
	if len(stored) != 0 {
		t.Error("OnNew fired before the download ended")
	}
	close(release)
	if a := <-stored; a.Kind != "motion" || a.Image == "" {
		t.Errorf("stored %+v, want the motion with its image", a)
	}
	cancel()
	<-done
}
