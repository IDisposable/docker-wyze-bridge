package main

import (
	"context"
	"errors"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
	"github.com/rs/zerolog"
)

const (
	hardwarePollDelay    = 30 * time.Second
	hardwarePollInterval = 5 * time.Minute
)

type hardwareReader interface {
	GetDeviceState(cam wyzeapi.CameraInfo) (*wyzeapi.DeviceState, error)
	GetHardwareState(cam wyzeapi.CameraInfo) (*wyzeapi.HardwareState, error)
}

// cardReader reads what a camera said about its microSD card at the login of
// its TUTK session. *wyzectl.Client has it.
type cardReader interface {
	GetCard(ctx context.Context, cam string) (wyzectl.Card, error)
}

// runHardwarePoller keeps the battery and the microSD card on the camera
// page current when there is no MQTT client, whose pollers read them
// otherwise.
func runHardwarePoller(ctx context.Context, api hardwareReader, cards cardReader, camMgr *camera.Manager, log zerolog.Logger) {
	wait := hardwarePollDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = hardwarePollInterval
		readCards(ctx, cards, camMgr.Cameras(), log)
		readHardware(ctx, api, camMgr.Cameras(), log)
	}
}

// readCards reads the microSD card of each TUTK camera with a live session.
func readCards(ctx context.Context, cards cardReader, cams []*camera.Camera, log zerolog.Logger) {
	for _, cam := range cams {
		if !cam.UsesTUTK() || cam.GetState() != camera.StateStreaming {
			continue
		}
		card, err := cards.GetCard(ctx, cam.Name())
		if err == nil {
			cam.SetSessionCard(card)
		} else if !errors.Is(err, wyzectl.ErrNoCard) && !errors.Is(err, wyzectl.ErrCameraOffline) {
			log.Debug().Err(err).Str("cam", cam.Name()).Msg("microSD card read failed")
		}
	}
}

// readHardware reads the battery level of the cameras whose level is not in
// the device list, and the hardware state of each camera that has one.
func readHardware(ctx context.Context, api hardwareReader, cams []*camera.Camera, log zerolog.Logger) {
	for _, cam := range cams {
		info := cam.GetInfo()
		for _, read := range []struct {
			what string
			has  bool
			run  func() error
		}{
			{"battery", info.HasBattery() && info.UsesDeviceMgmt(), func() error {
				state, err := api.GetDeviceState(info)
				if err == nil && state.Battery != nil {
					cam.SetBattery(*state.Battery)
				}
				return err
			}},
			{"hardware", info.HasHardwareState(), func() error {
				hw, err := api.GetHardwareState(info)
				if err == nil {
					cam.SetHardware(hw)
				}
				return err
			}},
		} {
			if !read.has {
				continue
			}
			if ctx.Err() != nil {
				return
			}
			if err := read.run(); err != nil {
				log.Debug().Err(err).Str("cam", cam.Name()).Msg(read.what + " read failed")
				if wyzeapi.IsBackoff(err) {
					return
				}
			}
		}
	}
}
