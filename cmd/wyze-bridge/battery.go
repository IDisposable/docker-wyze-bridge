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
	GetHardwareState(cam wyzeapi.CameraInfo) (*wyzeapi.HardwareState, error)
}

// runBatteryPoller keeps the battery level and the charging state on the
// camera page current when there is no MQTT client, whose cloud poller reads
// them otherwise.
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

// readBatteries reads the cameras whose battery level is not in the device
// list.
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
		if err == nil && state.Battery != nil {
			cam.SetBattery(*state.Battery)
		}
		if err == nil && info.HasHardwareState() {
			var hw *wyzeapi.HardwareState
			if hw, err = api.GetHardwareState(info); err == nil {
				cam.SetHardware(hw)
			}
		}
		if err != nil {
			log.Debug().Err(err).Str("cam", cam.Name()).Msg("battery read failed")
			if wyzeapi.IsBackoff(err) {
				return
			}
		}
	}
}
