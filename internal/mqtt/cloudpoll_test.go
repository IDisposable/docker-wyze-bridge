package mqtt

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

type fakeCloudReader struct {
	reads  []string
	err    error
	onRead func()
}

func (f *fakeCloudReader) read(cam wyzeapi.CameraInfo) error {
	f.reads = append(f.reads, cam.Name)
	if f.onRead != nil {
		f.onRead()
	}
	return f.err
}

func (f *fakeCloudReader) GetPropertyList(cam wyzeapi.CameraInfo) (map[string]string, error) {
	return map[string]string{"P1": "1"}, f.read(cam)
}

func (f *fakeCloudReader) GetDeviceState(cam wyzeapi.CameraInfo) (*wyzeapi.DeviceState, error) {
	on := true
	return &wyzeapi.DeviceState{Light: &on}, f.read(cam)
}

func TestPollInterval(t *testing.T) {
	for model, want := range map[string]time.Duration{
		"GW_GC1": lightPollInterval, "HL_PAN4": lightPollInterval,
		"ME_WCO3":        cloudPollInterval, // battery
		"GW_GC2":         cloudPollInterval, // no light
		"HL_CAM4":        lightPollInterval, // P1063
		"WYZE_CAKP2JFUS": cloudPollInterval, // not devicemgmt
	} {
		if got := pollInterval(wyzeapi.CameraInfo{Model: model}); got != want {
			t.Errorf("%s: %v, want %v", model, got, want)
		}
	}
}

func TestPollDue(t *testing.T) {
	c, got := recordingClient()
	cams := []*camera.Camera{
		camera.NewCamera(wyzeapi.CameraInfo{Name: "og", Model: "GW_GC1"}, "hd", true, false),
		camera.NewCamera(wyzeapi.CameraInfo{Name: "v3", Model: "WYZE_CAKP2JFUS"}, "hd", true, false),
	}
	r, due, now := &fakeCloudReader{}, map[string]time.Time{}, time.Now()
	poll := func(after time.Duration, want ...string) {
		t.Helper()
		r.reads = nil
		c.pollDue(context.Background(), r, cams, due, now.Add(after))
		if !slices.Equal(r.reads, want) {
			t.Errorf("after %v: read %v, want %v", after, r.reads, want)
		}
	}
	poll(0, "og", "v3")
	if got["wyze/og/spotlight"] != "on" {
		t.Errorf("published %v", got)
	}
	poll(lightPollInterval, "og")
	poll(cloudPollInterval, "og", "v3")

	r.err = errors.New("down")
	poll(cloudPollInterval+lightPollInterval, "og")
	r.err = nil
	poll(cloudPollInterval + 2*lightPollInterval) // a failed read waits longer
}

func TestPollSkipsAfterASet(t *testing.T) {
	c, got := recordingClient()
	cams := []*camera.Camera{camera.NewCamera(wyzeapi.CameraInfo{Name: "og", Model: "GW_GC1"}, "hd", true, false)}
	r, due := &fakeCloudReader{}, map[string]time.Time{}

	c.noteCloudSet("og")
	c.pollDue(context.Background(), r, cams, due, time.Now())
	if len(r.reads) != 0 {
		t.Error("read a camera just after a set")
	}

	r.onRead = func() { c.noteCloudSet("og") }
	c.pollDue(context.Background(), r, cams, due, time.Now().Add(cloudSettle+time.Second))
	if len(r.reads) != 1 || len(got) != 0 {
		t.Errorf("reads %v, published %v; a set during the read must drop the state", r.reads, got)
	}
}
