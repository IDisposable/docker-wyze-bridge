package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/lake"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

type fakePTZ struct{ moved, stepped, homed []string }

func (f *fakePTZ) PTZSwap(context.Context, string) wyzectl.Swap { return wyzectl.Swap{} }

func (f *fakePTZ) RotateByAction(_ context.Context, cam string, _ wyzectl.RotationDirection, _ uint8) error {
	f.moved = append(f.moved, cam)
	return nil
}
func (f *fakePTZ) Step(_ context.Context, id string, dir wyzectl.RotationDirection, deg int) error {
	f.stepped = append(f.stepped, fmt.Sprint(id, dir, deg))
	return nil
}
func (f *fakePTZ) SetPTZPosition(context.Context, string, uint8, uint16) error { return nil }
func (f *fakePTZ) GetPTZPosition(context.Context, string) (wyzectl.PTZPosition, error) {
	return wyzectl.PTZPosition{}, nil
}
func (f *fakePTZ) ResetRotation(_ context.Context, cam string) error {
	f.homed = append(f.homed, cam)
	return nil
}
func (f *fakePTZ) Home(ctx context.Context, id string, _ wyzeapi.CameraInfo) error {
	return f.ResetRotation(ctx, id)
}

type fakeActor struct{ actions []string }

func (f *fakeActor) Action(action string, _ any) error {
	f.actions = append(f.actions, action)
	return nil
}

func (f *fakeActor) SetProperty(string, any) error { return nil }

func TestPTZRouter(t *testing.T) {
	ctx := context.Background()
	tutk, actor := &fakePTZ{}, &fakeActor{}
	remote := lake.NewRemote(func(wyzeapi.CameraInfo) ([]wyzeapi.Waypoint, error) { return nil, nil })
	defer remote.Attach("lake", actor)()
	gwell := &fakePTZ{}
	r := ptzRouter{
		tutk: tutk, lake: remote, gwell: gwell,
		info: func(cam string) (wyzeapi.CameraInfo, bool) {
			return map[string]wyzeapi.CameraInfo{
				"lake": {Model: "HL_PAN4", MAC: "AABB"},
				"duo":  {Model: "GW_DUO", MAC: "GW_DUO_AABB"},
				"pan":  {Model: "HL_PAN2", MAC: "CCDD"},
			}[cam], cam == "duo"
		},
	}

	for _, cam := range []string{"lake", "pan", "duo"} {
		if err := r.RotateByAction(ctx, cam, wyzectl.RotationLeft, 5); err != nil {
			t.Errorf("%s: %v", cam, err)
		}
	}
	if len(tutk.moved) != 1 || tutk.moved[0] != "pan" || len(actor.actions) != 1 {
		t.Errorf("tutk moved %v, lake actions %v", tutk.moved, actor.actions)
	}
	if err := r.SetPTZPosition(ctx, "lake", 1, 1); !errors.Is(err, wyzectl.ErrNoPosition) {
		t.Errorf("SetPTZPosition = %v, want ErrNoPosition", err)
	}
	if len(gwell.moved) != 1 || gwell.moved[0] != "GW_DUO_AABB" {
		t.Errorf("gwell moved %v", gwell.moved)
	}
	if _, err := r.GetPTZPosition(ctx, "duo"); !errors.Is(err, wyzectl.ErrNoPosition) {
		t.Errorf("GetPTZPosition = %v, want ErrNoPosition", err)
	}
	for _, cam := range []string{"lake", "pan", "duo"} {
		if err := r.Step(ctx, cam, wyzectl.RotationLeft, 1); err != nil {
			t.Errorf("step of %s: %v", cam, err)
		}
	}

	if !slices.Equal(tutk.stepped, []string{fmt.Sprint("pan", wyzectl.RotationLeft, 1)}) ||
		!slices.Equal(gwell.stepped, []string{fmt.Sprint("GW_DUO_AABB", wyzectl.RotationLeft, 1)}) ||
		actor.actions[len(actor.actions)-1] != "camera-position::stop-move-position" {
		t.Errorf("stepped: tutk %v, gwell %v, lake %v", tutk.stepped, gwell.stepped, actor.actions)
	}
	for _, cam := range []string{"lake", "pan", "duo"} {
		if err := r.ResetRotation(ctx, cam); err != nil {
			t.Errorf("home of %s: %v", cam, err)
		}
	}
	if !slices.Equal(tutk.homed, []string{"pan"}) || !slices.Equal(gwell.homed, []string{"GW_DUO_AABB"}) ||
		actor.actions[len(actor.actions)-1] != "camera-position::reset-position" {
		t.Errorf("homed: tutk %v, gwell %v, lake %v", tutk.homed, gwell.homed, actor.actions)
	}
}
