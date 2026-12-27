package lake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

type fakeActor struct{ calls []string }

func (f *fakeActor) Action(action string, params any) error {
	b, err := json.Marshal(params)
	f.calls = append(f.calls, action+" "+string(b))
	return err
}

func (f *fakeActor) SetProperty(name string, value any) error {
	f.calls = append(f.calls, fmt.Sprintf("%s=%v", name, value))
	return nil
}

func TestRemoteCommands(t *testing.T) {
	home := false
	r := NewRemote(func(info wyzeapi.CameraInfo) ([]wyzeapi.Waypoint, error) {
		if info.MAC != "AABB" {
			t.Errorf("waypoints of %q", info.MAC)
		}
		return []wyzeapi.Waypoint{{Horizontal: 10, Vertical: 20}, {Horizontal: 1000, Vertical: 600, Home: home}}, nil
	})
	a := &fakeActor{}
	defer r.Attach("pan", a)()
	ctx := context.Background()
	info := wyzeapi.CameraInfo{MAC: "AABB"}

	if err := errors.Join(
		r.RotateByAction(ctx, "pan", wyzectl.RotationLeft, 5),
		r.RotateByAction(ctx, "pan", wyzectl.RotationStop, 5),
		r.Step(ctx, "pan", wyzectl.RotationUp, 1),
		r.GoToPoint(ctx, "pan", info, 2),
		r.Home(ctx, "pan", info),
		r.SetSiren(ctx, "pan", true),
		r.SetSiren(ctx, "pan", false),
		r.SetLight(ctx, "pan", "spotlight::on", true),
	); err != nil {
		t.Fatal(err)
	}
	home = true
	if err := r.Home(ctx, "pan", info); err != nil {
		t.Error(err)
	}
	want := []string{
		`camera-position::move-position {"direction":"left","step":1000}`,
		`camera-position::stop-move-position {}`,
		`camera-position::move-position {"direction":"up","step":1000}`,
		`camera-position::stop-move-position {}`,
		`camera-position::set-position {"horizontal":1000,"vertical":600}`,
		`camera-position::reset-position {}`,
		`siren::siren-on {}`,
		`siren::siren-off {}`,
		`spotlight::on=true`,
		`camera-position::set-position {"horizontal":1000,"vertical":600}`,
	}
	if err := r.SetLight(ctx, "gone", "spotlight::on", true); !errors.Is(err, wyzectl.ErrCameraOffline) {
		t.Errorf("light with no session: %v", err)
	}
	if !slices.Equal(a.calls, want) {
		t.Errorf("calls %v\nwant %v", a.calls, want)
	}
	for _, n := range []int{0, 3} {
		if err := r.GoToPoint(ctx, "pan", info, n); !errors.Is(err, wyzeapi.ErrNoWaypoint) {
			t.Errorf("point %d: %v", n, err)
		}
	}
	if err := r.RotateByAction(ctx, "pan", wyzectl.RotationDirection(9), 5); err == nil {
		t.Error("unknown direction accepted")
	}
}

// A canceled request must not leave the camera turning.
func TestRemoteStepStopsOnCancel(t *testing.T) {
	r := NewRemote(nil)
	a := &fakeActor{}
	r.Attach("pan", a)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := r.Step(ctx, "pan", wyzectl.RotationDown, 90); err != nil {
		t.Fatal(err)
	}
	if len(a.calls) != 2 || time.Since(start) > time.Second {
		t.Errorf("calls %v after %v", a.calls, time.Since(start))
	}
}

func TestRemoteSessions(t *testing.T) {
	r := NewRemote(nil)
	stop := func() error { return r.RotateByAction(context.Background(), "pan", wyzectl.RotationStop, 1) }
	if err := stop(); !errors.Is(err, wyzectl.ErrCameraOffline) {
		t.Errorf("no session: %v", err)
	}
	if err := r.GoToPoint(context.Background(), "pan", wyzeapi.CameraInfo{}, 1); !errors.Is(err, wyzectl.ErrCameraOffline) {
		t.Errorf("no session: %v", err)
	}
	if err := r.Home(context.Background(), "pan", wyzeapi.CameraInfo{}); !errors.Is(err, wyzectl.ErrCameraOffline) {
		t.Errorf("no session: %v", err)
	}
	older, newer := &fakeActor{}, &fakeActor{}
	releaseOlder := r.Attach("pan", older)
	releaseNewer := r.Attach("pan", newer)
	releaseOlder()
	if err := stop(); err != nil || len(newer.calls) != 1 || len(older.calls) != 0 {
		t.Errorf("err %v, older %v, newer %v", err, older.calls, newer.calls)
	}
	releaseNewer()
	if err := stop(); !errors.Is(err, wyzectl.ErrCameraOffline) {
		t.Errorf("after release: %v", err)
	}
}
