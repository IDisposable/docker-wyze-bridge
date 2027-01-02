package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
	"github.com/rs/zerolog"
)

type fakeStates struct {
	levels map[string]int
	reads  []string
}

func (f *fakeStates) GetDeviceState(cam wyzeapi.CameraInfo) (*wyzeapi.DeviceState, error) {
	f.reads = append(f.reads, cam.Name)
	level, ok := f.levels[cam.Name]
	if !ok {
		return nil, errors.New("no answer")
	}
	return &wyzeapi.DeviceState{Battery: &level}, nil
}

func (f *fakeStates) GetHardwareState(cam wyzeapi.CameraInfo) (*wyzeapi.HardwareState, error) {
	f.reads = append(f.reads, cam.Name+"/hardware")
	charging := true
	return &wyzeapi.HardwareState{Charging: &charging, Card: "none"}, nil
}

type fakeCards struct{ reads []string }

func (f *fakeCards) GetCard(_ context.Context, cam string) (wyzectl.Card, error) {
	f.reads = append(f.reads, cam)
	return wyzectl.Card{Status: 1, Capacity: 1000, Free: 250}, nil
}

func TestReadCards(t *testing.T) {
	add := func(name, model string, state camera.State) *camera.Camera {
		cam := camera.NewCamera(wyzeapi.CameraInfo{Name: name, Model: model}, "hd", true, false)
		cam.State = state
		return cam
	}
	live := add("v2", "WYZECP1_JEF", camera.StateStreaming)
	cards := &fakeCards{}
	readCards(context.Background(), cards, []*camera.Camera{
		live, add("idle", "WYZECP1_JEF", camera.StateOffline), add("og", "GW_GC1", camera.StateStreaming),
	}, zerolog.Nop())
	if want := []string{"v2"}; !slices.Equal(cards.reads, want) {
		t.Errorf("reads %v, want %v", cards.reads, want)
	}
	if info := live.GetInfo(); info.SDCard != "ready" || info.SDCardUsed == nil || *info.SDCardUsed != 75 {
		t.Errorf("card = %q, %v", info.SDCard, info.SDCardUsed)
	}
}

func TestReadHardware(t *testing.T) {
	var cams []*camera.Camera
	for _, c := range [][2]string{
		{"bell", "ME_DB1"},       // the read fails
		{"alley", "ME_WCO3"},     // has a level
		{"mains", "HL_PAN4"},     // card, no battery
		{"outdoor", "WVOD1"},     // level in the device list
		{"v3", "WYZE_CAKP2JFUS"}, // card, P-id properties
		{"v2", "WYZECP1_JEF"},    // neither
	} {
		cams = append(cams, camera.NewCamera(wyzeapi.CameraInfo{Name: c[0], Model: c[1]}, "hd", true, false))
	}
	api := &fakeStates{levels: map[string]int{"alley": 87}}
	readHardware(context.Background(), api, cams, zerolog.Nop())

	if want := []string{"bell", "bell/hardware", "alley", "alley/hardware", "mains/hardware", "v3/hardware"}; !slices.Equal(api.reads, want) {
		t.Errorf("reads %v, want %v", api.reads, want)
	}
	if got := cams[1].GetInfo().Battery; got == nil || *got != 87 {
		t.Errorf("alley battery = %v, want 87", got)
	}
	if got := cams[1].GetInfo().Charging; got == nil || !*got {
		t.Errorf("alley charging = %v, want true", got)
	}
	if got := cams[2].GetInfo().SDCard; got != "none" {
		t.Errorf("mains card = %q, want none", got)
	}
	if got := cams[0].GetInfo().Battery; got != nil {
		t.Errorf("bell battery = %d, want none", *got)
	}
}
