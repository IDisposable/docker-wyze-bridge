package camera

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestCameraMapSelection(t *testing.T) {
	bindings := []mapBinding{{"one", "Garden"}, {"two", "Gate"}, {"three", "Out"}, {"four", "Unknown"}, {"five", "Hall"}}
	eligible := []wyzeapi.CameraInfo{
		{Nickname: "Hall", MAC: "02-00-00-00-00-AB"},
		{Nickname: "Gate", MAC: "020000000002"},
		{Nickname: "Unknown", MAC: "010000000003"},
		{Nickname: "Garden", MAC: "020000000001"},
		{Nickname: "", MAC: "0200000000fe"},
	}
	var i mapInventory
	for n := range eligible {
		cam := &eligible[n]
		cam.Name = cam.NormalizedName()
		i.note(cam.Nickname, cam.MAC, true)
	}
	// These records are excluded before the manager sees eligible cameras.
	i.note("GARDEN!", "020000000004", true)
	i.note("Other", "02:00:00:00:00:02", true)
	i.note("Out", "020000000003", true)
	data, err := json.Marshal(i.project(bindings, eligible))
	if err != nil || string(data) != `[{"name":"one","mac":null},{"name":"two","mac":null},{"name":"three","mac":null},{"name":"four","mac":null},{"name":"five","mac":"0200000000ab"}]` {
		t.Fatal("unexpected projection")
	}
	for _, bad := range []string{"000000000000", "ff:ff:ff:ff:ff:ff", "02-00:00-00-00-00", "12", " 020000000003"} {
		if stationCandidate(bad) != "" {
			t.Fatal("invalid address accepted")
		}
	}
}

func TestCameraMapConfig(t *testing.T) {
	m, _ := discoveringManager(t)
	if m.cameraMap != nil {
		t.Fatal("enabled by default")
	}
	path := filepath.Join(t.TempDir(), "config.json")
	const valid = `{"url":"https://collector.example:9443/v1/camera-map","client_dns":"sender.example","cameras":[{"name":"one","nickname":"Garden"}]}`
	check := func(body string, want bool) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if (loadMapExporter(path) != nil) != want {
			t.Fatal("unexpected configuration result")
		}
	}
	check(valid, true)
	check(valid+" {}", false)
	for _, v := range []string{"http://collector.example", "https://user@collector.example", "https://collector.example?", "https://collector.example#frag", "https://*.example"} {
		check(strings.Replace(valid, "https://collector.example", v, 1), false)
	}
	check(strings.Replace(valid, `"url"`, `"url":"https://other.example","url"`, 1), false)
	check(strings.Replace(valid, `"name"`, `"extra":1,"name"`, 1), false)
	check(strings.Replace(valid, `}]`, `},{"name":"one","nickname":"Other"}]`, 1), false)
	check(strings.Replace(valid, "one", strings.Repeat("x", 1024), 1), false)
}

func TestCameraMapDiscovery(t *testing.T) {
	m, _ := discoveringManager(t)
	o := &mapExporter{config: mapConfig{Cameras: []mapBinding{{"one", "Backyard"}}}, changed: make(chan struct{}, 1)}
	m.cameraMap = o
	if err := m.Discover(t.Context()); err != nil {
		t.Fatal(err)
	}
	old := o.current(time.Now(), time.Hour)
	if old == nil || old.generation != 1 || len(old.rows) != 1 || old.rows[0].MAC != nil {
		t.Fatal("missing snapshot or accepted short address")
	}
	// No worker is draining the signal. Later discoveries must still complete.
	pending := o.begin()
	if _, err := m.Ignore(t.Context(), "backyard"); err != nil {
		t.Fatal(err)
	}
	if old.valid.Err() != context.Canceled || o.finish(pending, nil) {
		t.Fatal("selection change did not revoke outstanding state")
	}
	a, b := o.begin(), o.begin()
	observed := time.Unix(100, 0)
	fresh := &mapSnapshot{observed: observed, generation: b.attempt}
	o.finish(b, fresh)
	o.finish(a, nil)
	const interval = 30 * time.Minute
	deadline := observed.Add(interval + 5*time.Minute)
	if o.current(deadline, interval) != fresh ||
		o.current(deadline.Add(time.Nanosecond), interval) != nil ||
		o.current(observed, interval) != nil {
		t.Fatal("expiry or ownership failure")
	}
	stale, newest := o.begin(), o.begin()
	o.finish(newest, nil)
	o.finish(stale, &mapSnapshot{observed: observed, generation: stale.attempt})
	if o.current(observed, time.Hour) != nil || old.valid.Err() != context.Canceled || fresh.valid.Err() != context.Canceled {
		t.Fatal("failed discovery did not invalidate connection")
	}
}
