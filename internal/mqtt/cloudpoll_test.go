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
	hw     []string // hardware reads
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

func (f *fakeCloudReader) GetDeviceSettings(cam wyzeapi.CameraInfo) (map[string]string, error) {
	cam.Name += "/settings"
	return map[string]string{"night_vision": "auto", "irled": "on", "status_light": "off"}, f.read(cam)
}

func (f *fakeCloudReader) GetHardwareState(cam wyzeapi.CameraInfo) (*wyzeapi.HardwareState, error) {
	f.hw = append(f.hw, cam.Name)
	charging, source, total, used := true, 2, 30000, 15100
	return &wyzeapi.HardwareState{Charging: &charging, PowerSource: &source, Card: "ready", CardTotal: &total, CardUsed: &used}, f.err
}

func TestPollHardware(t *testing.T) {
	c, got := recordingClient()
	cam := camera.NewCamera(wyzeapi.CameraInfo{Name: "pro", Model: "AN_RSCW"}, "hd", true, false) // TUTK
	r, due, now := &fakeCloudReader{}, map[string]time.Time{}, time.Now()
	c.pollDue(context.Background(), r, []*camera.Camera{cam}, due, now)
	c.pollDue(context.Background(), r, []*camera.Camera{cam}, due, now.Add(lightPollInterval))
	if want := []string{"pro"}; !slices.Equal(r.hw, want) {
		t.Errorf("reads %v, want %v", r.hw, want)
	}
	for topic, want := range map[string]string{
		"charging": "on", "power_source": "2", "sd_card": "ready", "sd_card_total": "30000", "sd_card_used": "50",
	} {
		if got["wyze/pro/"+topic] != want {
			t.Errorf("%s = %q, want %q", topic, got["wyze/pro/"+topic], want)
		}
	}
	cam.UpdateInfo(wyzeapi.CameraInfo{Name: "pro", Model: "AN_RSCW"})
	if info := cam.GetInfo(); info.Charging == nil || !*info.Charging || info.SDCard != "ready" || info.SDCardUsed == nil {
		t.Errorf("a new device list removed the hardware state: %+v", info)
	}
}

func TestPollSettings(t *testing.T) {
	c, got := recordingClient()
	cams := []*camera.Camera{
		camera.NewCamera(wyzeapi.CameraInfo{Name: "pan", Model: "HL_PAN4"}, "hd", true, false),
		camera.NewCamera(wyzeapi.CameraInfo{Name: "og", Model: "GW_WC"}, "hd", true, false),    // no settings
		camera.NewCamera(wyzeapi.CameraInfo{Name: "pro", Model: "AN_RSCW"}, "hd", true, false), // TUTK
		// TUTK, but its state is not on the devicemgmt service.
		camera.NewCamera(wyzeapi.CameraInfo{Name: "flood", Model: "HL_CFL2", FWVersion: "4.53.6.0736"}, "hd", true, false),
	}
	r, due, now := &fakeCloudReader{}, map[string]time.Time{}, time.Now()
	c.pollDue(context.Background(), r, cams, due, now)
	c.pollDue(context.Background(), r, cams, due, now.Add(lightPollInterval))
	if want := []string{"pan", "pan/settings", "og", "pro", "flood", "flood/settings", "pan"}; !slices.Equal(r.reads, want) {
		t.Errorf("reads %v, want %v", r.reads, want)
	}
	for topic, want := range map[string]string{"night_vision": "auto", "irled": "1", "status_light": "2"} {
		if got["wyze/pan/"+topic] != want {
			t.Errorf("%s = %q, want %q", topic, got["wyze/pan/"+topic], want)
		}
	}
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
	poll(0, "og", "og/settings", "v3")
	if got["wyze/og/spotlight"] != "on" {
		t.Errorf("published %v", got)
	}
	poll(lightPollInterval, "og")
	poll(cloudPollInterval, "og", "og/settings", "v3")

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
	if len(r.reads) != 2 || got["wyze/og/spotlight"] != "" {
		t.Errorf("reads %v, published %v; a set during the read must drop the state", r.reads, got)
	}
}
