package alerts

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

type fakeAPI struct {
	events []map[string]any
	calls  int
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
	if err := m.Poll(context.Background()); err != nil {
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
	m.Poll(context.Background())
	if len(m.List("", 0)) != 2 {
		t.Error("duplicate alerts after re-poll")
	}
	m2 := NewManager(dir, time.Minute, 0, 10*time.Minute, api, cams, zerolog.Nop())
	if len(m2.List("", 0)) != 2 {
		t.Error("index not reloaded")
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
	m := NewManager(dir, time.Minute, 2*time.Hour, 10*time.Minute, api, func() []Camera { return []Camera{{Name: "porch", MAC: "AABB"}} }, zerolog.Nop())
	m.Poll(context.Background())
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
	m := NewManager(dir, time.Minute, 0, 10*time.Minute, &fakeAPI{}, func() []Camera { return nil }, zerolog.Nop())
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
	list := NewManager(dir, time.Minute, 0, 10*time.Minute, &fakeAPI{}, nil, zerolog.Nop()).List("", 0)
	if len(list) != 3 || list[0].Kind != "automation" || list[1].Kind != "event 99" || list[2].Kind != "sound" {
		t.Errorf("alerts = %+v", list)
	}
}

func TestPollAddsLateTagsAndClip(t *testing.T) {
	srv := media(t)
	now := time.Now().UnixMilli()
	e := ev(srv.URL, "AABB", now-20000, "1", file(srv.URL, "AABB/a.jpg", 1))
	e["tag_list"] = []any{}
	api := &fakeAPI{events: []map[string]any{e}}
	dir := t.TempDir()
	cams := func() []Camera { return []Camera{{Name: "porch", Nickname: "Porch", MAC: "AABB"}} }
	m := NewManager(dir, time.Minute, 0, 10*time.Minute, api, cams, zerolog.Nop())
	fired := 0
	m.OnNew(func(Alert) { fired++ })
	poll := func() Alert {
		t.Helper()
		if err := m.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		list := m.List("", 0)
		if len(list) != 1 {
			t.Fatalf("alerts = %+v", list)
		}
		return list[0]
	}
	if a := poll(); len(a.Tags) != 0 {
		t.Fatalf("tags before = %v", a.Tags)
	}
	e["tag_list"] = []any{float64(101)}
	e["file_list"] = append(e["file_list"].([]any), file(srv.URL, "AABB/a.mp4", 2))
	a := poll()
	if len(a.Tags) != 1 || a.Tags[0] != "person" {
		t.Fatalf("late tag not added: %v", a.Tags)
	}
	if a.Clip == "" {
		t.Fatal("late clip not added")
	}
	if _, err := os.Stat(filepath.Join(dir, a.Clip)); err != nil {
		t.Fatal(err)
	}
	e["tag_list"] = []any{}
	e["file_list"] = []any{}
	if a := poll(); len(a.Tags) != 1 || a.Clip == "" || a.Image == "" {
		t.Fatalf("lost or doubled: %+v", a)
	}
	if fired != 1 {
		t.Errorf("OnNew fired %d times", fired)
	}
	m2 := NewManager(dir, time.Minute, 0, 10*time.Minute, api, cams, zerolog.Nop())
	if l := m2.List("", 0); len(l) != 1 || len(l[0].Tags) != 1 {
		t.Errorf("after reload = %+v", l)
	}
}

func TestPollLookBackOff(t *testing.T) {
	srv := media(t)
	e := ev(srv.URL, "AABB", time.Now().UnixMilli()-20000, "1", file(srv.URL, "AABB/a.jpg", 1))
	e["tag_list"] = []any{}
	api := &fakeAPI{events: []map[string]any{e}}
	cams := func() []Camera { return []Camera{{Name: "porch", MAC: "AABB"}} }
	m := NewManager(t.TempDir(), time.Minute, 0, 0, api, cams, zerolog.Nop())
	for range 2 {
		if err := m.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		e["tag_list"] = []any{float64(101)}
	}
	if l := m.List("", 0); len(l) != 1 || len(l[0].Tags) != 0 {
		t.Errorf("read a stored event again: %+v", l)
	}
}

func TestLookBackSkipsPrunedAlerts(t *testing.T) {
	srv := media(t)
	now := time.Now()
	api := &fakeAPI{events: []map[string]any{
		ev(srv.URL, "AABB", now.Add(-3*time.Hour).UnixMilli(), "1", file(srv.URL, "AABB/old.jpg", 1)),
		ev(srv.URL, "AABB", now.Add(-time.Minute).UnixMilli(), "2", file(srv.URL, "AABB/new.jpg", 1)),
	}}
	dir := t.TempDir()
	start := func() *Manager {
		return NewManager(dir, time.Minute, 2*time.Hour, 24*time.Hour, api, func() []Camera { return []Camera{{Name: "porch", MAC: "AABB"}} }, zerolog.Nop())
	}
	m := start()
	if err := m.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.prune()
	m = start() // the index does not have the pruned alert
	if err := m.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if l := m.List("", 0); len(l) != 1 || l[0].Kind != "sound" {
		t.Errorf("stored a pruned alert again: %+v", l)
	}
}
