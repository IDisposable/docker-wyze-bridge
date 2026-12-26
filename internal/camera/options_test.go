package camera

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestSetOptionSavesByMAC(t *testing.T) {
	mgr, _ := newTestManager(t)
	var saved map[string]map[string]string
	mgr.OnOptionChange(func(_ *Camera, _ string, all map[string]map[string]string) { saved = all })
	info := wyzeapi.CameraInfo{Name: "front_door", Model: "GW_BE1", MAC: "AABBCCDDEEFF"}
	cam := NewCamera(info, "hd", true, false)
	mgr.cameras["front_door"] = cam
	ctx := context.Background()

	if mgr.AutoWake(cam) {
		t.Fatal("a battery model wakes by itself")
	}
	if err := mgr.SetOption(ctx, "front_door", config.OptAutoWake, "on"); err != nil {
		t.Fatal(err)
	}
	if !mgr.AutoWake(cam) || saved["AABBCCDDEEFF"][config.OptAutoWake] != "on" {
		t.Errorf("auto wake %v, saved %v", mgr.AutoWake(cam), saved)
	}
	if err := mgr.SetOption(ctx, "front_door", config.OptRecord, "on"); err != nil || !cam.Snapshot().Record {
		t.Errorf("record: %v, %v", cam.Snapshot().Record, err)
	}

	// The next start reads them before the camera has a name.
	next, _ := newTestManager(t)
	next.SetSavedOptions(saved)
	next.applyOptionsLocked("bell", info.MAC)
	if on, _ := next.cfg.CamAutoWake("bell"); !on || !next.cfg.CamRecord("bell") {
		t.Error("the options are lost after a restart")
	}

	for _, option := range []string{config.OptAutoWake, config.OptRecord} {
		if err := mgr.SetOption(ctx, "front_door", option, ""); err != nil {
			t.Fatal(err)
		}
	}
	if len(saved) != 0 || mgr.AutoWake(cam) || cam.Snapshot().Record {
		t.Errorf("default: saved %v", saved)
	}

	if err := mgr.SetOption(ctx, "front_door", config.OptAutoWake, "maybe"); !errors.Is(err, ErrBadOption) {
		t.Errorf("bad value: %v", err)
	}
	if err := mgr.SetOption(ctx, "porch", config.OptAutoWake, "on"); err == nil {
		t.Error("no error for a camera that does not exist")
	}
}

func TestSetOptionChangesTheExtraStreamsOnly(t *testing.T) {
	rec, client := newStreamRecorder(t)
	mgr, _ := newTestManager(t)
	mgr.SetGo2RTCAPI(client)
	cam := newDuo(mgr)
	ctx := context.Background()
	set := func(option, value string) {
		t.Helper()
		if err := mgr.SetOption(ctx, "yard", option, value); err != nil {
			t.Fatal(err)
		}
	}
	streams := func() (put, deleted []string) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		for name := range rec.put {
			put = append(put, name)
		}
		slices.Sort(put)
		deleted = rec.deleted
		rec.put, rec.deleted = map[string]string{}, nil
		return put, deleted
	}

	set(config.OptSubstream, "h264")
	if put, _ := streams(); len(put) != 0 {
		t.Errorf("offline camera: added %v", put)
	}
	cam.SetState(StateStreaming)
	set(config.OptSplitLenses, "on")
	if put, _ := streams(); !slices.Equal(put, []string{"yard_lens1", "yard_lens2", "yard_sub"}) {
		t.Errorf("on: added %v", put)
	}
	set(config.OptSplitLenses, "off")
	set(config.OptSubstream, "off")
	_, deleted := streams()
	for _, name := range []string{"yard_lens1", "yard_lens2", "yard_sub"} {
		if !slices.Contains(deleted, name) {
			t.Errorf("off: %s stays, deleted %v", name, deleted)
		}
	}
	if slices.Contains(deleted, "yard") {
		t.Error("the main stream was removed")
	}
}
