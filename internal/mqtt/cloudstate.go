package mqtt

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// cloudReader reads a camera's Wyze cloud state: by P-id, or from the
// devicemgmt service. *wyzeapi.Client has it.
type cloudReader interface {
	GetPropertyList(cam wyzeapi.CameraInfo) (map[string]string, error)
	GetDeviceState(cam wyzeapi.CameraInfo) (*wyzeapi.DeviceState, error)
	GetDeviceSettings(cam wyzeapi.CameraInfo) (map[string]string, error)
	GetHardwareState(cam wyzeapi.CameraInfo) (*wyzeapi.HardwareState, error)
}

// cloudPollInterval is how often the cloud properties of each camera
// are read. lightPollInterval is for a camera with a cloud light, to see
// a light that motion turns on: the OG keeps it on for 30 s. It is also for
// a garage door.
// cloudPollDelay is the wait before the first read, so discovery and the
// first connects go first. The cloud shows a command after about 3 s; for
// cloudSettle after one, a read can give the old value.
const (
	cloudPollInterval = 5 * time.Minute
	lightPollInterval = 25 * time.Second
	cloudPollDelay    = 30 * time.Second
	cloudSettle       = 10 * time.Second
)

// pollInterval is the time between the cloud reads of a camera. A battery
// camera has the normal interval: it is not known if a read wakes it.
func pollInterval(info wyzeapi.CameraInfo) time.Duration {
	if (info.ReportsMotionLight() || info.HasGarageDoor()) && !info.HasBattery() {
		return lightPollInterval
	}
	return cloudPollInterval
}

// PublishCloudInfo publishes what the last device list said about cam:
// the Wi-Fi signal on wifi (signal_strength) and rssi (dBm), and the
// battery level. A value the device list did not have is not published.
func (c *Client) PublishCloudInfo(cam *camera.Camera) {
	if !c.IsConnected() {
		return
	}
	info := cam.GetInfo()
	if info.SignalStrength != nil {
		c.publish(fmt.Sprintf("%s/%s/wifi", c.topic, cam.Name()), strconv.Itoa(*info.SignalStrength), true)
	}
	if info.RSSI != nil {
		c.publish(fmt.Sprintf("%s/%s/rssi", c.topic, cam.Name()), strconv.Itoa(*info.RSSI), true)
	}
	if info.Battery != nil {
		c.publish(fmt.Sprintf("%s/%s/battery", c.topic, cam.Name()), strconv.Itoa(*info.Battery), true)
	}
}

// RunCloudPoller reads the cloud state of each camera every pollInterval
// and publishes it. Blocks until ctx ends.
func (c *Client) RunCloudPoller(ctx context.Context) {
	reader, ok := c.wyzeAPI.(cloudReader)
	if !ok {
		return
	}
	due := map[string]time.Time{}
	wait := cloudPollDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = lightPollInterval
		if c.IsConnected() {
			c.pollDue(ctx, reader, c.camMgr.Cameras(), due, time.Now())
		}
	}
}

// pollDue reads the cameras whose time in due has come. A camera whose read
// failed waits cloudPollInterval.
func (c *Client) pollDue(ctx context.Context, reader cloudReader, cams []*camera.Camera, due map[string]time.Time, now time.Time) {
	for _, cam := range cams {
		if ctx.Err() != nil {
			return
		}
		name := cam.Name()
		if now.Before(due[name]) || c.cloudSetSince(name, now.Add(-cloudSettle)) {
			continue
		}
		interval := pollInterval(cam.GetInfo())
		err := c.pollCloud(reader, cam)
		if err != nil {
			interval = cloudPollInterval
			c.log.Debug().Err(err).Str("cam", name).Msg("cloud state read failed")
		}
		// The loop wakes each lightPollInterval; the second keeps a camera
		// from missing its turn by some milliseconds.
		due[name] = now.Add(interval - time.Second)
		if wyzeapi.IsBackoff(err) {
			return
		}

		// The settings and the hardware are requests of their own: Wyze can
		// refuse one that the camera does not have, and the state must still
		// come.
		for _, extra := range []struct {
			key  string
			has  bool
			poll func(cloudReader, *camera.Camera) error
		}{
			{"settings", readsCloudSettings(cam), c.pollSettings},
			{"hardware", cam.GetInfo().HasHardwareState(), c.pollHardware},
		} {
			key := name + "/" + extra.key
			if !extra.has || now.Before(due[key]) {
				continue
			}
			due[key] = now.Add(cloudPollInterval - time.Second)
			if err := extra.poll(reader, cam); err != nil {
				c.log.Debug().Err(err).Str("cam", name).Msg("cloud " + extra.key + " read failed")
				if wyzeapi.IsBackoff(err) {
					return
				}
			}
		}
	}
}

// readsCloudSettings says whether the poll reads the devicemgmt settings of
// cam. The local readback of a TUTK camera is newer, but it does not have the
// settings of a camera whose state is not on that service.
func readsCloudSettings(cam *camera.Camera) bool {
	info := cam.GetInfo()
	return info.HasCloudSettings() && !(cam.UsesTUTK() && info.UsesDeviceMgmt())
}

// pollHardware reads and publishes the hardware state of cam.
func (c *Client) pollHardware(reader cloudReader, cam *camera.Camera) error {
	hw, err := reader.GetHardwareState(cam.GetInfo())
	if err != nil {
		return err
	}
	cam.SetHardware(hw)
	pub := func(topic, payload string) {
		c.publish(fmt.Sprintf("%s/%s/%s", c.topic, cam.Name(), topic), payload, true)
	}
	if hw.Charging != nil {
		pub("charging", onOffWord(*hw.Charging))
	}
	if hw.Card != "" {
		pub("sd_card", hw.Card)
	}
	for topic, n := range map[string]*int{
		"power_source": hw.PowerSource, "sd_card_total": hw.CardTotal, "sd_card_used": hw.CardUsedPercent(),
	} {
		if n != nil {
			pub(topic, strconv.Itoa(*n))
		}
	}
	return nil
}

// pollSettings publishes the settings of a camera from the devicemgmt service.
func (c *Client) pollSettings(reader cloudReader, cam *camera.Camera) error {
	start := time.Now()
	settings, err := reader.GetDeviceSettings(cam.GetInfo())
	if err != nil || c.cloudSetSince(cam.Name(), start) {
		return err
	}
	c.publishSettingValues(cam.Name(), settings)
	return nil
}

// publishSettingValues publishes settings that were read, in the payloads the
// set handlers publish.
func (c *Client) publishSettingValues(camName string, settings map[string]string) {
	for name, word := range settings {
		if payload, ok := camcmd.Parse(name, word); ok {
			c.publish(fmt.Sprintf("%s/%s/%s", c.topic, camName, name), payload, true)
		}
	}
}

// PublishSettings publishes the settings that the WebUI read from a camera,
// but not just after a set: the read can have the old value.
func (c *Client) PublishSettings(camName string, settings map[string]string) {
	if c.IsConnected() && !c.cloudSetSince(camName, time.Now().Add(-cloudSettle)) {
		c.publishSettingValues(camName, settings)
	}
}

// gwellReader reads the settings of a camera through gwell-proxy.
// *gwellctl.Client has it.
type gwellReader interface {
	Settings(ctx context.Context, mac string) (map[string]int, error)
}

// readGwell reads and publishes the Gwell settings of a camera.
func (c *Client) readGwell(r gwellReader, camName string, info wyzeapi.CameraInfo) {
	start := time.Now()
	read, err := r.Settings(c.ctx(), info.MAC)
	if err != nil {
		c.log.Warn().Err(err).Str("cam", camName).Msg("cannot read the settings of the camera")
		return
	}
	if !c.cloudSetSince(camName, start) {
		c.publishSettingValues(camName, camcmd.GwellValues(info, read))
	}
}

// noteCloudSet records that the bridge just set something on a camera.
func (c *Client) noteCloudSet(camName string) {
	c.cloudSets.Store(camName, time.Now())
}

func (c *Client) cloudSetSince(camName string, t time.Time) bool {
	at, ok := c.cloudSets.Load(camName)
	return ok && at.(time.Time).After(t)
}

// pollCloud reads and publishes the cloud state of cam. It drops the state
// when the bridge set something during the read.
func (c *Client) pollCloud(reader cloudReader, cam *camera.Camera) error {
	info, start := cam.GetInfo(), time.Now()
	if info.UsesDeviceMgmt() {
		state, err := reader.GetDeviceState(info)
		if err != nil {
			return err
		}
		if !c.cloudSetSince(cam.Name(), start) {
			c.publishDeviceState(cam, state)
		}
		return nil
	}
	props, err := reader.GetPropertyList(info)
	if err != nil {
		return err
	}
	if !c.cloudSetSince(cam.Name(), start) {
		c.publishCloudProps(cam, props)
	}
	return nil
}

// publishDeviceState publishes the state of a devicemgmt camera in the
// payloads the set handlers publish. Motion detection comes from the cloud
// only for a camera with no TUTK session, as in publishCloudProps.
func (c *Client) publishDeviceState(cam *camera.Camera, state *wyzeapi.DeviceState) {
	pub := func(topic string, v *bool, on, off string) {
		if v == nil {
			return
		}
		payload := off
		if *v {
			payload = on
		}
		c.publish(fmt.Sprintf("%s/%s/%s", c.topic, cam.Name(), topic), payload, true)
	}
	pub("power", state.Power, "on", "off")
	if state.Power != nil {
		cam.ReadPower(onOffWord(*state.Power))
	}
	pub("notifications", state.Notifications, "1", "2")
	if !cam.UsesTUTK() {
		pub("motion_detection", state.Motion, "1", "2")
	}
	pub("alarm", state.Siren, "on", "off")
	pub("spotlight", state.Light, "on", "off")
	if state.Battery != nil {
		cam.SetBattery(*state.Battery)
		c.publish(fmt.Sprintf("%s/%s/battery", c.topic, cam.Name()), strconv.Itoa(*state.Battery), true)
	}
}

// publishCloudProps publishes the cloud properties that two or more
// sources agree on (wyzeapy, wyze-api, wyze-sdk), in the payloads the
// set handler publishes:
//
//	P1    notifications, 1 on, 0 off
//	P1047 motion detection, 1 on, 0 off; P1029 on the Outdoor Cam
//	P1049 siren, 1 on, 2 off
//	P1056 light accessory, 1 on, 2 off; the garage door with HL_CGDC, 1
//	      open, 2 and 0 closed
//	P1063 the V4's own light, 1 on, 2 off (tested)
//
// It also publishes the PropSettings of the camera.
//
// Motion detection comes from the cloud only for a camera with no TUTK
// session; for a TUTK camera the local readback is newer.
func (c *Client) publishCloudProps(cam *camera.Camera, props map[string]string) {
	name := cam.Name()
	info := cam.GetInfo()
	pub := func(topic, payload string) {
		c.publish(fmt.Sprintf("%s/%s/%s", c.topic, name, topic), payload, true)
	}
	if v, ok := zeroOffSwitch(props["P1"]); ok {
		pub("notifications", v)
	}
	if !cam.UsesTUTK() {
		if v, ok := zeroOffSwitch(props[info.MotionPID()]); ok {
			pub("motion_detection", v)
		}
	}
	if v, ok := onOffWordProp(props["P1049"]); ok {
		pub("alarm", v)
	}
	if v, ok := onOffWordProp(props[info.LightPID()]); ok {
		pub("spotlight", v)
	}
	c.publishSettingValues(name, info.PropSettings(props))
	// While the door moves, the cloud can have the old state.
	if info.HasGarageDoor() && !c.cloudSetSince(name, time.Now().Add(-wyzeapi.GarageMoveTime)) {
		if open, ok := wyzeapi.GarageDoorOpen(props["P1056"]); ok && open {
			pub("garage_door", "open")
		} else if ok {
			pub("garage_door", "closed")
		}
	}
}

// zeroOffSwitch maps a cloud "1" / "0" to the switch payload "1" / "2".
func zeroOffSwitch(v string) (string, bool) {
	switch v {
	case "1":
		return "1", true
	case "0":
		return "2", true
	}
	return "", false
}

// onOffWordProp maps a cloud "1" / "2" to "on" / "off".
func onOffWordProp(v string) (string, bool) {
	switch v {
	case "1":
		return "on", true
	case "2":
		return "off", true
	}
	return "", false
}
