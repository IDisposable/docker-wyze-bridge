package mqtt

import (
	"context"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

type fakeReader struct {
	params map[string]any
	vp     wyzectl.VideoParam
	err    error
	mu     sync.Mutex
	reads  int
	vpHits int
	ir     wyzectl.IRRange
	night  wyzectl.NightTrigger
	light  *wyzectl.LightInfo
	card   *wyzectl.Card
}

func (f *fakeReader) GetCard(context.Context, string) (wyzectl.Card, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.card == nil {
		return wyzectl.Card{}, wyzectl.ErrNoCard
	}
	return *f.card, nil
}

func (f *fakeReader) GetLight(context.Context, string) (wyzectl.LightInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.light == nil {
		return wyzectl.LightInfo{}, wyzectl.ErrNoLight
	}
	return *f.light, nil
}

func (f *fakeReader) GetNightTrigger(context.Context, string) (wyzectl.NightTrigger, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.night == "" {
		return "", wyzectl.ErrNoNightTrigger
	}
	return f.night, nil
}

func (f *fakeReader) GetIRRange(context.Context, string) (wyzectl.IRRange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ir == "" {
		return "", wyzectl.ErrNoIRRange
	}
	return f.ir, nil
}

func (f *fakeReader) GetParams(context.Context, string) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.params, f.err
}

func (f *fakeReader) GetVideoParam(context.Context, string) (wyzectl.VideoParam, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vpHits++
	return f.vp, nil
}

func capture(c *Client) func() map[string]string {
	var mu sync.Mutex
	got := map[string]string{}
	c.publishHook = byEntity(c.dtopic, func(topic, payload string, _ bool) {
		mu.Lock()
		got[topic] = payload
		mu.Unlock()
	})
	return func() map[string]string {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(got)
	}
}

func TestReadParams(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS"}, "hd", true, false)
	c := testClient(cam, &fakeControl{}, false)
	got := capture(c)
	r := &fakeReader{
		// K10020 without bitrate and resolution, as on firmware 4.51.
		params: map[string]any{"1": float64(2), "2": float64(3), "5": float64(20), "6": "1", "13": float64(1), "21": float64(2), "50": float64(1), "99": float64(7), "7": float64(9)},
		vp:     wyzectl.VideoParam{Bitrate: 180, Res: 1, FPS: 15},
	}
	if err := c.readParams(context.Background(), r, "v3"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"wyze/v3/status_light":     "off",
		"wyze/v3/night_vision":     "auto",
		"wyze/v3/fps":              "20",
		"wyze/v3/hor_flip":         "off",
		"wyze/v3/motion_detection": "on",
		"wyze/v3/motion_tagging":   "off",
		"wyze/v3/irled":            "on",
		"wyze/v3/bitrate":          "180",
		"wyze/v3/res":              "1",
	}
	if g := got(); !maps.Equal(g, want) {
		t.Errorf("published %v\nwant %v", g, want)
	}
	if r.vpHits != 1 {
		t.Errorf("K10050 reads = %d, want 1", r.vpHits)
	}

	// With bitrate and resolution in K10020, no K10050 read.
	on := true
	r.light = &wyzectl.LightInfo{On: &on}
	r.params = map[string]any{"3": float64(120), "4": float64(2), "8": float64(1), "23": float64(255)}
	r.vpHits = 0
	if err := c.readParams(context.Background(), r, "v3"); err != nil {
		t.Fatal(err)
	}
	if r.vpHits != 0 || got()["wyze/v3/bitrate"] != "120" {
		t.Errorf("K10050 reads = %d, bitrate %q", r.vpHits, got()["wyze/v3/bitrate"])
	}
	g := got()
	if g["wyze/v3/time_watermark"] != "on" || g["wyze/v3/motion_sensitivity"] != "100" || g["wyze/v3/spotlight"] != "on" {
		t.Errorf("published %v", g)
	}
}

func TestNightTrigger(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS", MAC: "AABB"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, false)
	got := capture(c)
	config := c.dtopic + "/select/AABB_night_trigger/config"
	r := &fakeReader{params: map[string]any{"2": float64(3)}}
	c.reader = r

	// A camera that does not report the setting gets no select.
	if err := c.readParams(context.Background(), r, "v3"); err != nil {
		t.Fatal(err)
	}
	c.PublishDiscovery(cam)
	if g := got(); g[config] != "" || g["wyze/v3/night_trigger"] != "" {
		t.Errorf("published for a camera without the setting: %v", g)
	}

	r.night = wyzectl.NightTriggerDark
	if err := c.readParams(context.Background(), r, "v3"); err != nil {
		t.Fatal(err)
	}
	if g := got(); g[config] == "" || g["wyze/v3/night_trigger"] != "dark" {
		t.Errorf("published %v", g)
	}
	got = capture(c)
	c.PublishDiscovery(cam)
	if got()[config] == "" {
		t.Error("discovery does not repeat the select")
	}

	c.dispatchSet("v3", "night_trigger", "dusk")
	settle(t, c, "v3")
	if !slices.Equal(ctl.settings, []string{"v3:night_trigger=dusk"}) || got()["wyze/v3/night_trigger"] != "dusk" {
		t.Errorf("sent %v, published %v", ctl.settings, got())
	}
}

func TestIRRange(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS", MAC: "AABB"}, "hd", true, false)
	ctl := &fakeControl{}
	c := testClient(cam, ctl, false)
	got := capture(c)
	config := c.dtopic + "/select/AABB_ir_range/config"
	r := &fakeReader{params: map[string]any{"50": float64(1)}}
	c.reader = r

	// A camera with one IR group gets no select.
	if err := c.readParams(context.Background(), r, "v3"); err != nil {
		t.Fatal(err)
	}
	c.PublishDiscovery(cam)
	if _, ok := got()[config]; ok {
		t.Error("select published for a camera with one IR group")
	}

	// The first report publishes the select, and discovery repeats it.
	// Param 50 reads off with near on; irled is on.
	r.ir, r.params = wyzectl.IRRangeNear, map[string]any{"50": float64(2)}
	if err := c.readParams(context.Background(), r, "v3"); err != nil {
		t.Fatal(err)
	}
	if g := got(); g[config] == "" || g["wyze/v3/ir_range"] != "near" || g["wyze/v3/irled"] != "on" {
		t.Errorf("published %v", g)
	}
	got = capture(c)
	c.PublishDiscovery(cam)
	if got()[config] == "" {
		t.Error("discovery does not repeat the select")
	}

	// A command reads the camera again, so irled follows.
	r.mu.Lock()
	r.ir, r.params = wyzectl.IRRangeOff, map[string]any{"50": float64(2)}
	r.mu.Unlock()
	c.dispatchSet("v3", "ir_range", "off")
	settle(t, c, "v3") // the command
	settle(t, c, "v3") // the read that it queued
	if !slices.Equal(ctl.settings, []string{"v3:ir_range=off"}) {
		t.Errorf("sent %v", ctl.settings)
	}
	if g := got(); g["wyze/v3/ir_range"] != "off" || g["wyze/v3/irled"] != "off" {
		t.Errorf("published %v", g)
	}
}

func TestHandleGetCommand(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS"}, "hd", true, false)
	c := testClient(cam, &fakeControl{}, false)
	got := capture(c)
	plain := &fakeReader{}
	woken := &fakeReader{params: map[string]any{"1": float64(1)}}
	c.reader, c.wokenReader = plain, woken

	c.handleGetCommand("v3", "status_light")
	settle(t, c, "v3")
	if woken.reads != 1 || plain.reads != 0 {
		t.Errorf("woken reads %d, plain reads %d; want the woken reader", woken.reads, plain.reads)
	}
	if got()["wyze/v3/status_light"] != "on" {
		t.Errorf("published %v", got())
	}

	c.handleGetCommand("v3", "notifications")
	settle(t, c, "v3")
	if woken.reads != 1 {
		t.Error("a property with no readback read the camera")
	}

	webrtc := camera.NewCamera(wyzeapi.CameraInfo{Name: "door", Model: "AN_RDB1"}, "hd", true, false)
	c.camMgr.InjectCamera("door", webrtc)
	c.handleGetCommand("door", "status_light")
	settle(t, c, "door")
	if woken.reads != 1 {
		t.Error("a WebRTC camera was read over TUTK")
	}
}

func TestPollParamsSkipsWhileWaiting(t *testing.T) {
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS"}, "hd", true, false)
	c := testClient(cam, &fakeControl{}, false)
	capture(c)
	r := &fakeReader{err: wyzectl.ErrCameraOffline}
	c.reader = r

	block := make(chan struct{})
	c.runOrdered("v3", func() { <-block })
	c.pollParams("v3")
	c.pollParams("v3")
	close(block)
	settle(t, c, "v3")
	if r.reads != 1 {
		t.Errorf("reads = %d, want 1", r.reads)
	}
	c.pollParams("v3")
	settle(t, c, "v3")
	if r.reads != 2 {
		t.Errorf("reads after the first finished = %d, want 2", r.reads)
	}
}
