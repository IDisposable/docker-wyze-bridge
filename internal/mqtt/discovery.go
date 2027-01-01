package mqtt

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// haDevice returns the HA device block for a camera. Captures a
// single snapshot so the multi-field read can't tear against a
// concurrent UpdateInfo.
func haDevice(cam *camera.Camera) map[string]any {
	info := cam.GetInfo()
	return map[string]any{
		"identifiers":  []string{"wyze_" + info.MAC},
		"name":         info.Nickname,
		"model":        info.Model,
		"manufacturer": "Wyze",
		"sw_version":   info.FWVersion,
	}
}

// PublishAllDiscovery publishes HA MQTT discovery messages for all cameras
// and the bridge-wide sensors.
func (c *Client) PublishAllDiscovery() {
	c.PublishBridgeDiscovery()
	for _, cam := range c.camMgr.Cameras() {
		c.PublishDiscovery(cam)
		c.publishMetricsDiscovery(cam)
	}
}

// PublishDiscovery publishes HA MQTT discovery messages for a single camera.
func (c *Client) PublishDiscovery(cam *camera.Camera) {
	info := cam.GetInfo()
	name := cam.Name()
	mac := info.MAC
	device := haDeviceFromInfo(info)

	// Camera entity
	c.publishDiscoveryConfig(fmt.Sprintf("%s/camera/%s/config", c.dtopic, mac), map[string]any{
		"name":                  info.Nickname,
		"unique_id":             "wyze_" + mac,
		"topic":                 fmt.Sprintf("%s/%s/thumbnail", c.topic, name),
		"availability_topic":    fmt.Sprintf("%s/%s/state", c.topic, name),
		"payload_available":     "connected",
		"payload_not_available": "disconnected",
		"device":                device,
	})

	c.publishLensDiscovery(cam, info, device)

	// Stream switch entity
	c.publishDiscoveryConfig(fmt.Sprintf("%s/switch/%s_stream/config", c.dtopic, mac), c.whenAvailable(name, false, map[string]any{
		"name":          info.Nickname + " Stream",
		"unique_id":     "wyze_" + mac + "_stream",
		"state_topic":   fmt.Sprintf("%s/%s/state", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/state/set", c.topic, name),
		"payload_on":    "start",
		"payload_off":   "stop",
		"state_on":      "connected",
		"state_off":     "disconnected",
		"device":        device,
	}))

	// Power switch entity
	c.publishDiscoveryConfig(fmt.Sprintf("%s/switch/%s_power/config", c.dtopic, mac), c.whenAvailable(name, false, map[string]any{
		"name":          info.Nickname + " Power",
		"unique_id":     "wyze_" + mac + "_power",
		"state_topic":   fmt.Sprintf("%s/%s/power", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/power/set", c.topic, name),
		"payload_on":    "on",
		"payload_off":   "off",
		"state_on":      "on",
		"state_off":     "off",
		"device":        device,
	}))

	// Reboot button entity
	c.publishDiscoveryConfig(fmt.Sprintf("%s/button/%s_reboot/config", c.dtopic, mac), map[string]any{
		"name":          info.Nickname + " Reboot",
		"unique_id":     "wyze_" + mac + "_reboot",
		"command_topic": fmt.Sprintf("%s/%s/power/set", c.topic, name),
		"payload_press": "restart",
		"device":        device,
	})

	// Reconnect drops and opens the stream; the camera keeps running.
	c.publishDiscoveryConfig(fmt.Sprintf("%s/button/%s_reconnect/config", c.dtopic, mac), map[string]any{
		"name":          info.Nickname + " Reconnect",
		"unique_id":     "wyze_" + mac + "_reconnect",
		"command_topic": fmt.Sprintf("%s/%s/stream/restart", c.topic, name),
		"payload_press": "PRESS",
		"icon":          "mdi:connection",
		"device":        device,
	})

	// Snapshot button entity
	c.publishDiscoveryConfig(fmt.Sprintf("%s/button/%s_snapshot/config", c.dtopic, mac), map[string]any{
		"name":          info.Nickname + " Snapshot",
		"unique_id":     "wyze_" + mac + "_snapshot",
		"command_topic": fmt.Sprintf("%s/%s/snapshot/take", c.topic, name),
		"payload_press": "take",
		"device":        device,
	})

	// Quality select entity
	c.publishDiscoveryConfig(fmt.Sprintf("%s/select/%s_quality/config", c.dtopic, mac), map[string]any{
		"name":                  info.Nickname + " Quality",
		"unique_id":             "wyze_" + mac + "_quality",
		"state_topic":           fmt.Sprintf("%s/%s/quality", c.topic, name),
		"command_topic":         fmt.Sprintf("%s/%s/set/quality", c.topic, name),
		"options":               []string{"hd", "sd"},
		"availability_topic":    fmt.Sprintf("%s/%s/state", c.topic, name),
		"payload_available":     "connected",
		"payload_not_available": "disconnected",
		"device":                device,
	})

	// Audio switch entity
	c.publishDiscoveryConfig(fmt.Sprintf("%s/switch/%s_audio/config", c.dtopic, mac), map[string]any{
		"name":                  info.Nickname + " Audio",
		"unique_id":             "wyze_" + mac + "_audio",
		"state_topic":           fmt.Sprintf("%s/%s/audio", c.topic, name),
		"command_topic":         fmt.Sprintf("%s/%s/set/audio", c.topic, name),
		"payload_on":            "true",
		"payload_off":           "false",
		"state_on":              "true",
		"state_off":             "false",
		"availability_topic":    fmt.Sprintf("%s/%s/state", c.topic, name),
		"payload_available":     "connected",
		"payload_not_available": "disconnected",
		"device":                device,
	})

	paths := c.paths(cam, info)
	live := cam.UsesTUTK()
	// setting registers a setting, or removes its entity from a camera that
	// has no command for it. A TUTK camera keeps it during a fallback.
	setting := func(component, property string, cfg map[string]any) {
		topic := fmt.Sprintf("%s/%s/%s_%s/config", c.dtopic, component, mac, property)
		if !paths.Has(property) && !info.IsTutkStreamer() {
			c.publish(topic, "", true)
			return
		}
		c.publishDiscoveryConfig(topic, c.whenAvailable(name, live, cfg))
	}

	// Night vision select entity
	setting("select", "night_vision", map[string]any{
		"name":          info.Nickname + " Night Vision",
		"unique_id":     "wyze_" + mac + "_night_vision",
		"state_topic":   fmt.Sprintf("%s/%s/night_vision", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/night_vision", c.topic, name),
		"options":       []string{"auto", "on", "off"},
		"device":        device,
	})

	// Camera settings. The state topics also carry the values the camera
	// reports (readback.go).
	setting("switch", "irled", map[string]any{
		"name":          info.Nickname + " IR",
		"unique_id":     "wyze_" + mac + "_irled",
		"state_topic":   fmt.Sprintf("%s/%s/irled", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/irled", c.topic, name),
		"payload_on":    "1",
		"payload_off":   "2",
		"device":        device,
	})

	setting("switch", "motion_detection", map[string]any{
		"name":          info.Nickname + " Motion Detection",
		"unique_id":     "wyze_" + mac + "_motion_detection",
		"state_topic":   fmt.Sprintf("%s/%s/motion_detection", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/motion_detection", c.topic, name),
		"payload_on":    "1",
		"payload_off":   "2",
		"device":        device,
	})

	setting("switch", "hor_flip", map[string]any{
		"name":          info.Nickname + " Flip Horizontal",
		"unique_id":     "wyze_" + mac + "_hor_flip",
		"state_topic":   fmt.Sprintf("%s/%s/hor_flip", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/hor_flip", c.topic, name),
		"payload_on":    "2", // the camera's flip value: 1 normal, 2 flipped
		"payload_off":   "1",
		"device":        device,
	})

	setting("switch", "ver_flip", map[string]any{
		"name":          info.Nickname + " Flip Vertical",
		"unique_id":     "wyze_" + mac + "_ver_flip",
		"state_topic":   fmt.Sprintf("%s/%s/ver_flip", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/ver_flip", c.topic, name),
		"payload_on":    "2",
		"payload_off":   "1",
		"device":        device,
	})

	c.publishCloudDiscovery(name, mac, info, device)
	c.publishDetections(name, mac, info, device)
	c.publishSettings(name, mac, paths, live, device)
	if info.HasGarageDoor() {
		c.publishGarageDoor(name, mac, info.Nickname, device)
	}

	for topic, cfg := range c.healthDiscovery(name, mac, info.Nickname, device) {
		c.publishDiscoveryConfig(topic, cfg)
	}

	// TUTK-only controls require a local IOCtrl session.
	if !cam.UsesTUTK() {
		c.publishCloudControls(name, mac, paths, device)
		if m, _ := c.liveMover(cam, info); m != nil {
			c.publishCruisePoint(name, mac, info.Nickname, device)
			c.publishHome(name, mac, info.Nickname+" Go Home", device)
			c.publishArrows(name, mac, info.Nickname, device)
		}
		return
	}
	c.publishTutkControls(name, mac, info.Nickname, device, info.MayHaveLight())
	if _, ok := c.irRange.Load(name); ok {
		c.publishIRRange(name, mac, info.Nickname, true, device)
	}
	if _, ok := c.nightTrigger.Load(name); ok {
		c.publishNightTrigger(name, mac, info.Nickname, true, device)
	}
	if info.IsPanCam() {
		c.publishCruisePoint(name, mac, info.Nickname, device)
		c.publishHome(name, mac, info.Nickname+" Reset Rotation", device)
		c.publishArrows(name, mac, info.Nickname, device)
	}
}

// whenAvailable adds the availability of an entity of camera name: its stream
// for one that needs it (live), else the bridge.
func (c *Client) whenAvailable(name string, live bool, cfg map[string]any) map[string]any {
	cfg["availability_topic"] = fmt.Sprintf("%s/bridge/state", c.topic)
	cfg["payload_available"], cfg["payload_not_available"] = "online", "offline"
	if live {
		cfg["availability_topic"] = fmt.Sprintf("%s/%s/state", c.topic, name)
		cfg["payload_available"], cfg["payload_not_available"] = "connected", "disconnected"
	}
	return cfg
}

// LensID identifies one lens in unique IDs: the camera's MAC and the lens.
func LensID(mac string, l camera.Lens) string {
	return fmt.Sprintf("%s_lens%d", mac, l.Number)
}

// publishLensDiscovery registers a camera entity for each lens of a camera
// with stacked pictures, on the camera's device. It removes the entities
// when the lenses have no streams.
func (c *Client) publishLensDiscovery(cam *camera.Camera, info wyzeapi.CameraInfo, device map[string]any) {
	lenses := c.camMgr.Lenses(cam)
	if len(lenses) == 0 {
		for n := 1; n <= info.StackedLenses(); n++ {
			c.publish(fmt.Sprintf("%s/camera/%s/config", c.dtopic, LensID(info.MAC, camera.Lens{Number: n})), "", true)
		}
		return
	}
	for _, l := range lenses {
		id := LensID(info.MAC, l)
		c.publishDiscoveryConfig(fmt.Sprintf("%s/camera/%s/config", c.dtopic, id), map[string]any{
			"name":                  l.Nickname,
			"unique_id":             "wyze_" + id,
			"topic":                 fmt.Sprintf("%s/%s/thumbnail", c.topic, l.Stream),
			"availability_topic":    fmt.Sprintf("%s/%s/state", c.topic, cam.Name()),
			"payload_available":     "connected",
			"payload_not_available": "disconnected",
			"device":                device,
		})
	}
}

// publishCloudControls registers what the bridge switches on a camera that
// does not stream over TUTK.
func (c *Client) publishCloudControls(name, mac string, paths camcmd.Paths, device map[string]any) {
	info := paths.Info
	if paths.Has("status_light") {
		c.publishStatusLight(name, mac, info.Nickname, false, device)
	}
	if paths.Has("motion_tagging") {
		c.publishMotionTagging(name, mac, info.Nickname, false, device)
	}
	if paths.Has("night_trigger") {
		c.publishNightTrigger(name, mac, info.Nickname, false, device)
	}
	if paths.Has("spotlight") {
		c.publishSpotlight(name, mac, info.Nickname, false, device)
	}
	if paths.Has("siren") && c.sirenEnabled {
		c.publishSiren(name, mac, info.Nickname, info.IsLakeStreamer() && !info.HasCloudSiren(), device)
	}
}

// publishCloudDiscovery registers the entities that come from the Wyze
// cloud: the notifications switch, the Wi-Fi sensors when the device list
// has them, the battery level and charging state of a battery camera, and
// the microSD card.
func (c *Client) publishCloudDiscovery(name, mac string, info wyzeapi.CameraInfo, device map[string]any) {
	topic := func(component, suffix string) string {
		return fmt.Sprintf("%s/%s/%s_%s/config", c.dtopic, component, mac, suffix)
	}
	c.publishDiscoveryConfig(topic("switch", "notifications"), map[string]any{
		"name":          info.Nickname + " Notifications",
		"unique_id":     "wyze_" + mac + "_notifications",
		"state_topic":   fmt.Sprintf("%s/%s/notifications", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/notifications", c.topic, name),
		"payload_on":    "1",
		"payload_off":   "2",
		"icon":          "mdi:bell",
		"device":        device,
	})
	if info.HasBattery() {
		c.publishDiscoveryConfig(topic("sensor", "battery"), map[string]any{
			"name":                info.Nickname + " Battery",
			"unique_id":           "wyze_" + mac + "_battery",
			"state_topic":         fmt.Sprintf("%s/%s/battery", c.topic, name),
			"device_class":        "battery",
			"unit_of_measurement": "%",
			"state_class":         "measurement",
			"entity_category":     "diagnostic",
			"device":              device,
		})
	}
	if info.ReportsCharging() {
		c.publishDiscoveryConfig(topic("binary_sensor", "charging"), map[string]any{
			"name":            info.Nickname + " Charging",
			"unique_id":       "wyze_" + mac + "_charging",
			"state_topic":     fmt.Sprintf("%s/%s/charging", c.topic, name),
			"payload_on":      "on",
			"payload_off":     "off",
			"device_class":    "battery_charging",
			"entity_category": "diagnostic",
			"device":          device,
		})
	}
	card, space := info.ReportsCard()
	if card {
		c.publishDiscoveryConfig(topic("sensor", "sd_card"), map[string]any{
			"name":            info.Nickname + " SD Card",
			"unique_id":       "wyze_" + mac + "_sd_card",
			"state_topic":     fmt.Sprintf("%s/%s/sd_card", c.topic, name),
			"device_class":    "enum",
			"options":         wyzeapi.CardStates,
			"icon":            "mdi:micro-sd",
			"entity_category": "diagnostic",
			"device":          device,
		})
	}
	if space {
		c.publishDiscoveryConfig(topic("sensor", "sd_card_used"), map[string]any{
			"name":                info.Nickname + " SD Card Used",
			"unique_id":           "wyze_" + mac + "_sd_card_used",
			"state_topic":         fmt.Sprintf("%s/%s/sd_card_used", c.topic, name),
			"unit_of_measurement": "%",
			"state_class":         "measurement",
			"icon":                "mdi:micro-sd",
			"entity_category":     "diagnostic",
			"device":              device,
		})
	} else if card {
		c.publish(topic("sensor", "sd_card_used"), "", true)
	}
	if info.SignalStrength != nil {
		c.publishDiscoveryConfig(topic("sensor", "wifi"), map[string]any{
			"name":            info.Nickname + " Wi-Fi Signal",
			"unique_id":       "wyze_" + mac + "_wifi",
			"state_topic":     fmt.Sprintf("%s/%s/wifi", c.topic, name),
			"state_class":     "measurement",
			"entity_category": "diagnostic",
			"icon":            "mdi:wifi",
			"device":          device,
		})
	}
	if info.RSSI != nil {
		c.publishDiscoveryConfig(topic("sensor", "rssi"), map[string]any{
			"name":                info.Nickname + " RSSI",
			"unique_id":           "wyze_" + mac + "_rssi",
			"state_topic":         fmt.Sprintf("%s/%s/rssi", c.topic, name),
			"device_class":        "signal_strength",
			"unit_of_measurement": "dBm",
			"state_class":         "measurement",
			"entity_category":     "diagnostic",
			"device":              device,
		})
	}
}

// light is false for a camera with no light; it gets no spotlight switch.
func (c *Client) publishTutkControls(name, mac, nickname string, device map[string]any, light bool) {
	avail := map[string]any{
		"availability_topic":    fmt.Sprintf("%s/%s/state", c.topic, name),
		"payload_available":     "connected",
		"payload_not_available": "disconnected",
		"device":                device,
	}
	c.publishStatusLight(name, mac, nickname, true, device)
	c.publishMotionTagging(name, mac, nickname, true, device)

	bitrate := map[string]any{
		"name":          nickname + " Bitrate",
		"unique_id":     "wyze_" + mac + "_bitrate",
		"state_topic":   fmt.Sprintf("%s/%s/bitrate", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/bitrate", c.topic, name),
		"min":           1,
		"max":           1000,
	}
	maps.Copy(bitrate, avail)
	c.publishDiscoveryConfig(fmt.Sprintf("%s/number/%s_bitrate/config", c.dtopic, mac), bitrate)

	fps := map[string]any{
		"name":          nickname + " FPS",
		"unique_id":     "wyze_" + mac + "_fps",
		"state_topic":   fmt.Sprintf("%s/%s/fps", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/fps", c.topic, name),
		"min":           1,
		"max":           30,
	}
	maps.Copy(fps, avail)
	c.publishDiscoveryConfig(fmt.Sprintf("%s/number/%s_fps/config", c.dtopic, mac), fps)

	if light {
		c.publishSpotlight(name, mac, nickname, true, device)
	} else {
		c.publish(fmt.Sprintf("%s/switch/%s_spotlight/config", c.dtopic, mac), "", true)
	}

	photo := map[string]any{
		"name":          nickname + " Take Photo",
		"unique_id":     "wyze_" + mac + "_take_photo",
		"command_topic": fmt.Sprintf("%s/%s/set/take_photo", c.topic, name),
		"payload_press": "press",
	}
	maps.Copy(photo, avail)
	c.publishDiscoveryConfig(fmt.Sprintf("%s/button/%s_take_photo/config", c.dtopic, mac), photo)

	if c.sirenEnabled {
		c.publishSiren(name, mac, nickname, true, device)
	}
}

func (c *Client) publishIRRange(name, mac, nickname string, live bool, device map[string]any) {
	c.publishSelect(name, mac, "ir_range", nickname+" IR Range", "mdi:led-on", []string{"off", "near", "far"}, live, device)
}

func (c *Client) publishNightTrigger(name, mac, nickname string, live bool, device map[string]any) {
	c.publishSelect(name, mac, "night_trigger", nickname+" Night Vision Trigger", "mdi:weather-sunset-down", []string{"dusk", "dark"}, live, device)
}

func (c *Client) publishSelect(name, mac, property, label, icon string, options []string, live bool, device map[string]any) {
	c.publishDiscoveryConfig(fmt.Sprintf("%s/select/%s_%s/config", c.dtopic, mac, property), c.whenAvailable(name, live, map[string]any{
		"name":          label,
		"unique_id":     "wyze_" + mac + "_" + property,
		"state_topic":   fmt.Sprintf("%s/%s/%s", c.topic, name, property),
		"command_topic": fmt.Sprintf("%s/%s/set/%s", c.topic, name, property),
		"options":       options,
		"icon":          icon,
		"device":        device,
	}))
}

func (c *Client) publishStatusLight(name, mac, nickname string, live bool, device map[string]any) {
	c.publishDiscoveryConfig(fmt.Sprintf("%s/switch/%s_status_light/config", c.dtopic, mac), c.whenAvailable(name, live, map[string]any{
		"name":          nickname + " Status Light",
		"unique_id":     "wyze_" + mac + "_status_light",
		"state_topic":   fmt.Sprintf("%s/%s/status_light", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/status_light", c.topic, name),
		"payload_on":    "1",
		"payload_off":   "2",
		"device":        device,
	}))
}

func (c *Client) publishMotionTagging(name, mac, nickname string, live bool, device map[string]any) {
	c.publishDiscoveryConfig(fmt.Sprintf("%s/switch/%s_motion_tagging/config", c.dtopic, mac), c.whenAvailable(name, live, map[string]any{
		"name":          nickname + " Motion Tagging",
		"unique_id":     "wyze_" + mac + "_motion_tagging",
		"state_topic":   fmt.Sprintf("%s/%s/motion_tagging", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/motion_tagging", c.topic, name),
		"payload_on":    "1",
		"payload_off":   "2",
		"device":        device,
	}))
}

func (c *Client) publishSpotlight(name, mac, nickname string, live bool, device map[string]any) {
	c.publishDiscoveryConfig(fmt.Sprintf("%s/switch/%s_spotlight/config", c.dtopic, mac), c.whenAvailable(name, live, map[string]any{
		"name":          nickname + " Spotlight",
		"unique_id":     "wyze_" + mac + "_spotlight",
		"state_topic":   fmt.Sprintf("%s/%s/spotlight", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/spotlight", c.topic, name),
		"payload_on":    "on",
		"payload_off":   "off",
		"device":        device,
	}))
}

func (c *Client) publishSiren(name, mac, nickname string, live bool, device map[string]any) {
	c.publishDiscoveryConfig(fmt.Sprintf("%s/siren/%s_alarm/config", c.dtopic, mac), c.whenAvailable(name, live, map[string]any{
		"name":          nickname + " Siren",
		"unique_id":     "wyze_" + mac + "_alarm",
		"state_topic":   fmt.Sprintf("%s/%s/alarm", c.topic, name),
		"command_topic": fmt.Sprintf("%s/%s/set/alarm", c.topic, name),
		"payload_on":    "on",
		"payload_off":   "off",
		"device":        device,
	}))
}

// publishGarageDoor registers the door as a cover, or as a sensor when
// set/garage_door is not allowed. The door works with no stream, so it has no
// availability topic.
func (c *Client) publishGarageDoor(name, mac, nickname string, device map[string]any) {
	topic := func(component string) string {
		return fmt.Sprintf("%s/%s/%s_garage_door/config", c.dtopic, component, mac)
	}
	cfg := map[string]any{
		"name":        nickname + " Garage Door",
		"unique_id":   "wyze_" + mac + "_garage_door",
		"state_topic": fmt.Sprintf("%s/%s/garage_door", c.topic, name),
		"device":      device,
	}
	kind, other := "cover", "binary_sensor"
	if c.garageDoor {
		cfg["command_topic"] = fmt.Sprintf("%s/%s/set/garage_door", c.topic, name)
		cfg["device_class"] = "garage"
		cfg["payload_open"], cfg["payload_close"] = "open", "close"
		cfg["payload_stop"] = nil // no stop button
	} else {
		kind, other = other, kind
		cfg["device_class"] = "garage_door"
		cfg["payload_on"], cfg["payload_off"] = "open", "closed"
	}
	c.publish(topic(other), "", true)
	c.publishDiscoveryConfig(topic(kind), cfg)
}

// publishHome registers the button that sends a pan camera home.
func (c *Client) publishHome(name, mac, label string, device map[string]any) {
	c.publishDiscoveryConfig(fmt.Sprintf("%s/button/%s_reset_rotation/config", c.dtopic, mac), map[string]any{
		"name":                  label,
		"unique_id":             "wyze_" + mac + "_reset_rotation",
		"command_topic":         fmt.Sprintf("%s/%s/set/reset_rotation", c.topic, name),
		"payload_press":         "press",
		"availability_topic":    fmt.Sprintf("%s/%s/state", c.topic, name),
		"payload_available":     "connected",
		"payload_not_available": "disconnected",
		"device":                device,
	})
}

// arrows are the buttons that turn a pan camera by one step.
var arrows = []struct{ dir, label, icon string }{
	{"left", "Pan Left", "mdi:arrow-left"},
	{"right", "Pan Right", "mdi:arrow-right"},
	{"up", "Tilt Up", "mdi:arrow-up"},
	{"down", "Tilt Down", "mdi:arrow-down"},
}

func (c *Client) publishArrows(name, mac, nickname string, device map[string]any) {
	for _, a := range arrows {
		c.publishDiscoveryConfig(fmt.Sprintf("%s/button/%s_step_%s/config", c.dtopic, mac, a.dir), c.whenAvailable(name, true, map[string]any{
			"name":          nickname + " " + a.label,
			"unique_id":     "wyze_" + mac + "_step_" + a.dir,
			"command_topic": fmt.Sprintf("%s/%s/set/rotary_step", c.topic, name),
			"payload_press": a.dir,
			"icon":          a.icon,
			"device":        device,
		}))
	}
}

// publishCruisePoint registers the select for the points that the Wyze app
// stores, up to 4.
func (c *Client) publishCruisePoint(name, mac, nickname string, device map[string]any) {
	c.publishDiscoveryConfig(fmt.Sprintf("%s/select/%s_cruise_point/config", c.dtopic, mac), map[string]any{
		"name":                  nickname + " Cruise Point",
		"unique_id":             "wyze_" + mac + "_cruise_point",
		"state_topic":           fmt.Sprintf("%s/%s/cruise_point", c.topic, name),
		"command_topic":         fmt.Sprintf("%s/%s/set/cruise_point", c.topic, name),
		"options":               []string{"1", "2", "3", "4"},
		"availability_topic":    fmt.Sprintf("%s/%s/state", c.topic, name),
		"payload_available":     "connected",
		"payload_not_available": "disconnected",
		"device":                device,
	})
}

// haDeviceFromInfo builds the HA device block from a pre-captured
// CameraInfo snapshot. Used when the caller already has a consistent
// Info (from GetInfo) and wants to avoid a second lock acquisition.
func haDeviceFromInfo(info wyzeapi.CameraInfo) map[string]any {
	return map[string]any{
		"identifiers":  []string{"wyze_" + info.MAC},
		"name":         info.Nickname,
		"model":        info.Model,
		"manufacturer": "Wyze",
		"sw_version":   info.FWVersion,
	}
}

// RemoveDiscovery publishes empty discovery configs to remove a
// camera's HA entities. Components + per-component suffixes must
// match what PublishDiscovery / publishMetricsDiscovery emit or
// entities will linger.
func (c *Client) RemoveDiscovery(mac string) {
	entities := []struct {
		component string
		suffix    string
	}{
		{"camera", ""},
		{"camera", "_lens1"},
		{"camera", "_lens2"},
		{"switch", "_stream"},
		{"switch", "_power"},
		{"button", "_reboot"},
		{"button", "_reconnect"},
		{"switch", "_notifications"},
		{"sensor", "_wifi"},
		{"sensor", "_rssi"},
		{"sensor", "_battery"},
		{"binary_sensor", "_charging"},
		{"sensor", "_sd_card"},
		{"sensor", "_sd_card_used"},
		{"button", "_snapshot"},
		{"select", "_quality"},
		{"select", "_night_vision"},
		{"switch", "_audio"},
		{"switch", "_irled"},
		{"select", "_ir_range"},
		{"select", "_night_trigger"},
		{"switch", "_status_light"},
		{"switch", "_motion_detection"},
		{"switch", "_motion_tagging"},
		{"number", "_bitrate"},
		{"number", "_fps"},
		{"switch", "_hor_flip"},
		{"switch", "_ver_flip"},
		{"switch", "_recording"},
		{"switch", "_spotlight"},
		{"siren", "_alarm"},
		{"cover", "_garage_door"},
		{"binary_sensor", "_garage_door"},
		{"button", "_take_photo"},
		{"light", "_bulb"},
		{"select", "_cruise_point"},
		{"button", "_reset_rotation"},
		{"button", "_step_left"},
		{"button", "_step_right"},
		{"button", "_step_up"},
		{"button", "_step_down"},
		{"binary_sensor", "_stream_ok"},
		{"sensor", "_video"},
		{"event", "_event"},
		{"event", "_ring"},
	}
	for _, s := range detections {
		c.publish(fmt.Sprintf("%s/binary_sensor/%s_%s/config", c.dtopic, mac, s.label), "", true)
	}
	for _, ctl := range camcmd.Controls {
		if ctl.Press {
			for _, o := range ctl.Options {
				c.publish(c.buttonTopic(mac, ctl, o), "", true)
			}
		} else if ctl.Icon != "" {
			c.publish(fmt.Sprintf("%s/%s/%s_%s/config", c.dtopic, component(ctl), mac, ctl.Property), "", true)
		}
	}
	for _, e := range entities {
		c.publish(fmt.Sprintf("%s/%s/%s%s/config", c.dtopic, e.component, mac, e.suffix), "", true)
	}
}

func (c *Client) publishDiscoveryConfig(topic string, config map[string]any) {
	if uid, ok := config["unique_id"].(string); ok {
		if _, set := config["default_entity_id"]; !set {
			component, _, _ := strings.Cut(strings.TrimPrefix(topic, c.dtopic+"/"), "/")
			config["default_entity_id"] = EntityID(component, uid)
		}
	}
	data, err := json.Marshal(config)
	if err != nil {
		c.log.Error().Err(err).Str("topic", topic).Msg("failed to marshal discovery config")
		return
	}
	c.publish(topic, string(data), true)
}

// EntityID is the HA entity ID the bridge asks for with
// default_entity_id: the component and the unique_id, lowercased, with
// any character HA does not permit changed to '_'. HA uses it only when
// it first registers the entity.
func EntityID(component, uniqueID string) string {
	id := []byte(strings.ToLower(uniqueID))
	for i, ch := range id {
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') {
			id[i] = '_'
		}
	}
	return component + "." + string(id)
}
