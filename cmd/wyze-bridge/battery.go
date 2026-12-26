package main

import (
	"context"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/rs/zerolog"
)

const (
	batteryPollDelay    = 30 * time.Second
	batteryPollInterval = 5 * time.Minute
)

type deviceStateReader interface {
	GetDeviceState(cam wyzeapi.CameraInfo) (*wyzeapi.DeviceState, error)
}

// runBatteryPoller keeps the battery level on the camera page current when
// there is no MQTT client, whose cloud poller reads it otherwise.
func runBatteryPoller(ctx context.Context, api deviceStateReader, camMgr *camera.Manager, log zerolog.Logger) {
	wait := batteryPollDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = batteryPollInterval
		readBatteries(ctx, api, camMgr.Cameras(), log)
	}
}

// readBatteries reads the level of the cameras whose level is not in the
// device list.
func readBatteries(ctx context.Context, api deviceStateReader, cams []*camera.Camera, log zerolog.Logger) {
	for _, cam := range cams {
		if ctx.Err() != nil {
			return
		}
		info := cam.GetInfo()
		if !info.HasBattery() || !info.UsesDeviceMgmt() {
			continue
		}
		state, err := api.GetDeviceState(info)
		if err != nil {
			log.Debug().Err(err).Str("cam", cam.Name()).Msg("battery level read failed")
			if wyzeapi.IsBackoff(err) {
				return
			}
			continue
		}
		if state.Battery != nil {
			cam.SetBattery(*state.Battery)
		}
	}
}
