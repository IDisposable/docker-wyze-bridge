package main

import (
	"context"
	"errors"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/lake"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

type fakePTZ struct{ moved []string }

func (f *fakePTZ) PTZSwap(context.Context, string) wyzectl.Swap { return wyzectl.Swap{} }

func (f *fakePTZ) RotateByAction(_ context.Context, cam string, _ wyzectl.RotationDirection, _ uint8) error {
	f.moved = append(f.moved, cam)
	return nil
}
func (f *fakePTZ) SetPTZPosition(context.Context, string, uint8, uint16) error { return nil }
func (f *fakePTZ) GetPTZPosition(context.Context, string) (wyzectl.PTZPosition, error) {
	return wyzectl.PTZPosition{}, nil
}
func (f *fakePTZ) ResetRotation(context.Context, string) error { return nil }

type fakeActor struct{ actions []string }

func (f *fakeActor) Action(action string, _ any) error {
	f.actions = append(f.actions, action)
	return nil
}

func (f *fakeActor) SetProperty(string, any) error { return nil }

func TestPTZRouter(t *testing.T) {
	ctx := context.Background()
	tutk, actor, remote := &fakePTZ{}, &fakeActor{}, lake.NewRemote(nil)
	defer remote.Attach("lake", actor)()
	gwell := &fakePTZ{}
	r := ptzRouter{
		tutk: tutk, lake: remote, gwell: gwell,
		isLake:   func(cam string) bool { return cam == "lake" },
		gwellMAC: func(cam string) string { return map[string]string{"duo": "GW_DUO_AABB"}[cam] },
	}

	for _, cam := range []string{"lake", "pan", "duo"} {
		if err := r.RotateByAction(ctx, cam, wyzectl.RotationLeft, 5); err != nil {
			t.Errorf("%s: %v", cam, err)
		}
	}
	if len(tutk.moved) != 1 || tutk.moved[0] != "pan" || len(actor.actions) != 1 {
		t.Errorf("tutk moved %v, lake actions %v", tutk.moved, actor.actions)
	}
	if err := r.SetPTZPosition(ctx, "lake", 1, 1); !errors.Is(err, lake.ErrNoPosition) {
		t.Errorf("SetPTZPosition = %v, want ErrNoPosition", err)
	}
	if len(gwell.moved) != 1 || gwell.moved[0] != "GW_DUO_AABB" {
		t.Errorf("gwell moved %v", gwell.moved)
	}
	if _, err := r.GetPTZPosition(ctx, "duo"); !errors.Is(err, lake.ErrNoPosition) {
		t.Errorf("GetPTZPosition = %v, want ErrNoPosition", err)
	}
	if err := r.ResetRotation(ctx, "pan"); err != nil {
		t.Errorf("ResetRotation on TUTK = %v", err)
	}
}
