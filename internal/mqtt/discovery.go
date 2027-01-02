package mqtt

import (
	"fmt"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

const (
	// categoryConfig is for a setting, categoryDiagnostic for the health of
	// the device. Home Assistant keeps both out of the automatic dashboards,
	// the areas and the voice assistants.
	categoryConfig     = "config"
	categoryDiagnostic = "diagnostic"
)

// PublishAllDiscovery publishes the discovery message of the bridge and of
// each camera.
func (c *Client) PublishAllDiscovery() {
	if c.holdDiscovery.Load() {
		return // onConnect publishes all of them after the migration
	}
	c.PublishBridgeDiscovery()
	for _, cam := range c.camMgr.Cameras() {
		c.PublishDiscovery(cam)
	}
}

// PublishDiscovery publishes the discovery message and the capabilities of a
// camera.
func (c *Client) PublishDiscovery(cam *camera.Camera) {
	if c.holdDiscovery.Load() {
		return
	}
	info, name := cam.GetInfo(), cam.Name()
	d := c.cameraDevice(name, info)
	// A TUTK camera keeps its entities during a fallback to WebRTC.
	tutk := cam.UsesTUTK() || info.IsTutkStreamer()
	paths := c.paths(cam, info)
	paths.TUTK = paths.TUTK || tutk

	d.addStream(c.camMgr.Lenses(cam), info)
	d.addSettings(paths, tutk)
	d.addCloud(info)
	_, card := c.card.Load(name)
	_, space := c.cardUsed.Load(name)
	d.addCard(info, card, space)
	d.addDetections(c.events, info)
	c.publishDetectionStates(name, info)
	if info.HasGarageDoor() {
		d.addGarageDoor(c.garageDoor)
	}
	d.addHealth()
	d.addControls(paths, tutk)
	d.addReported(c.reported(name, paths), tutk)
	if c.sirenEnabled && paths.Has("siren") {
		cloud := !tutk && (!info.IsLakeStreamer() || info.HasCloudSiren())
		d.addWhen(!cloud, "siren", "alarm", "Siren", d.onOff("alarm", nil))
	}
	if tutk {
		d.addTutk()
	}
	if tutk && info.IsPanCam() {
		d.addPan("Reset Rotation")
	} else if m, _ := c.liveMover(cam, info); m != nil {
		d.addPan("Go Home")
	}
	d.publish()
	c.publishCapabilities(cam, paths)
}

// RemoveDiscovery removes the device of a camera from Home Assistant.
func (c *Client) RemoveDiscovery(mac string) {
	c.publish(c.deviceTopic("wyze_"+mac), "", true)
}

// LensID identifies one lens in unique IDs: the camera's MAC and the lens.
func LensID(mac string, l camera.Lens) string {
	return fmt.Sprintf("%s_lens%d", mac, l.Number)
}

// onOff adds the topics and payloads of a switch for a setting.
func (d *haDevice) onOff(property string, more map[string]any) map[string]any {
	cfg := map[string]any{
		"state_topic":   d.topic(property),
		"command_topic": d.set(property),
		"payload_on":    "on",
		"payload_off":   "off",
	}
	for k, v := range more {
		cfg[k] = v
	}
	return cfg
}

// config is onOff for a switch in the configuration section.
func (d *haDevice) config(property string) map[string]any {
	return d.onOff(property, map[string]any{"entity_category": categoryConfig})
}

// addStream registers the pictures and what the bridge does with the stream.
func (d *haDevice) addStream(lenses []camera.Lens, info wyzeapi.CameraInfo) {
	d.addLive("camera", "", "", map[string]any{"topic": d.topic("thumbnail")})
	for n := 1; n <= info.StackedLenses(); n++ {
		d.remove("camera", fmt.Sprintf("lens%d", n))
	}
	for _, l := range lenses {
		d.addLive("camera", fmt.Sprintf("lens%d", l.Number), fmt.Sprintf("Lens %d", l.Number), map[string]any{
			"topic": fmt.Sprintf("%s/%s/thumbnail", d.c.topic, l.Stream),
		})
	}
	d.add("switch", "stream", "Stream", map[string]any{
		"state_topic":   d.topic("state"),
		"command_topic": d.topic("state/set"),
		"payload_on":    "start",
		"payload_off":   "stop",
		"state_on":      "connected",
		"state_off":     "disconnected",
	})
	d.add("switch", "power", "Power", map[string]any{
		"state_topic":   d.topic("power"),
		"command_topic": d.topic("power/set"),
		"payload_on":    "on",
		"payload_off":   "off",
	})
	d.add("switch", "recording", "Recording", map[string]any{
		"state_topic":   d.topic("recording"),
		"command_topic": d.topic("record/set"),
		"payload_on":    "on",
		"payload_off":   "off",
		"icon":          "mdi:record-rec",
	})
	d.add("button", "reboot", "Reboot", map[string]any{
		"command_topic":   d.topic("power/set"),
		"payload_press":   "restart",
		"device_class":    "restart",
		"entity_category": categoryConfig,
	})
	// Reconnect drops and opens the stream; the camera keeps running.
	d.add("button", "reconnect", "Reconnect", map[string]any{
		"command_topic":   d.topic("stream/restart"),
		"payload_press":   "PRESS",
		"icon":            "mdi:connection",
		"entity_category": categoryConfig,
	})
	d.add("button", "snapshot", "Snapshot", map[string]any{
		"command_topic": d.topic("snapshot/take"),
		"payload_press": "take",
	})
	d.addLive("select", "quality", "Quality", map[string]any{
		"state_topic":     d.topic("quality"),
		"command_topic":   d.set("quality"),
		"options":         []string{"hd", "sd"},
		"entity_category": categoryConfig,
	})
	d.addLive("switch", "audio", "Audio", d.config("audio"))
}

// addSettings registers the settings of the camera that have a special entity,
// and removes those that it has no command for.
func (d *haDevice) addSettings(paths camcmd.Paths, live bool) {
	for _, s := range []struct{ property, name string }{
		{"irled", "IR"},
		{"motion_detection", "Motion Detection"},
		{"hor_flip", "Flip Horizontal"},
		{"ver_flip", "Flip Vertical"},
		{"status_light", "Status Light"},
		{"motion_tagging", "Motion Tagging"},
	} {
		if paths.Has(s.property) {
			d.addWhen(live, "switch", s.property, s.name, d.config(s.property))
		} else {
			d.remove("switch", s.property)
		}
	}
	if paths.Has("night_vision") {
		d.addSelect(live, "night_vision", "Night Vision", "", []string{"auto", "on", "off"})
	} else {
		d.remove("select", "night_vision")
	}
	// The Cam v3 does not say if it has the light accessory.
	if paths.Has("spotlight") || live && paths.Info.MayHaveLight() {
		d.addWhen(live, "switch", "spotlight", "Spotlight", d.onOff("spotlight", nil))
	} else {
		d.remove("switch", "spotlight")
	}
}

func (d *haDevice) addSelect(live bool, property, name, icon string, options []string) {
	cfg := map[string]any{
		"state_topic":     d.topic(property),
		"command_topic":   d.set(property),
		"options":         options,
		"entity_category": categoryConfig,
	}
	if icon != "" {
		cfg["icon"] = icon
	}
	d.addWhen(live, "select", property, name, cfg)
}

// addReported registers the settings that only some cameras of a model report.
func (d *haDevice) addReported(has map[string]bool, live bool) {
	if has["ir_range"] {
		d.addSelect(live, "ir_range", "IR Range", "mdi:led-on", []string{"off", "near", "far"})
	}
	if has["night_trigger"] {
		d.addSelect(live, "night_trigger", "Night Vision Trigger", "mdi:weather-sunset-down", []string{"dusk", "dark"})
	}
}

// reported says which settings of camcmd.Control.Reported the camera has. A
// TUTK camera has one after it reported it.
func (c *Client) reported(name string, paths camcmd.Paths) map[string]bool {
	_, ir := c.irRange.Load(name)
	_, trigger := c.nightTrigger.Load(name)
	local := paths.Info.IsTutkStreamer()
	return map[string]bool{
		"ir_range":      ir,
		"night_trigger": trigger || !local && paths.Has("night_trigger"),
	}
}

// addCloud registers the entities that come from the Wyze cloud: the
// notifications switch, the Wi-Fi sensors when the device list has them, the
// battery level and charging state of a battery camera.
func (d *haDevice) addCloud(info wyzeapi.CameraInfo) {
	sensor := func(component, suffix, name string, cfg map[string]any) {
		cfg["state_topic"], cfg["entity_category"] = d.topic(suffix), categoryDiagnostic
		d.add(component, suffix, name, cfg)
	}
	notify := d.config("notifications")
	notify["icon"] = "mdi:bell"
	d.add("switch", "notifications", "Notifications", notify)
	if info.HasBattery() {
		sensor("sensor", "battery", "Battery", map[string]any{
			"device_class":        "battery",
			"unit_of_measurement": "%",
			"state_class":         "measurement",
		})
	}
	if info.ReportsCharging() {
		sensor("binary_sensor", "charging", "Charging", map[string]any{
			"payload_on":   "on",
			"payload_off":  "off",
			"device_class": "battery_charging",
		})
	}
	if info.SignalStrength != nil {
		sensor("sensor", "wifi", "Wi-Fi Signal", map[string]any{
			"state_class":        "measurement",
			"icon":               "mdi:wifi",
			"enabled_by_default": false,
		})
	}
	if info.RSSI != nil {
		sensor("sensor", "rssi", "RSSI", map[string]any{
			"device_class":        "signal_strength",
			"unit_of_measurement": "dBm",
			"state_class":         "measurement",
			"enabled_by_default":  false,
		})
	}
}

// addCard registers the microSD card: of a devicemgmt camera by its model, of
// another camera after it reported the card and the space.
func (d *haDevice) addCard(info wyzeapi.CameraInfo, card, space bool) {
	sensor := func(suffix, name string, cfg map[string]any) {
		cfg["state_topic"], cfg["entity_category"], cfg["icon"] = d.topic(suffix), categoryDiagnostic, "mdi:micro-sd"
		d.add("sensor", suffix, name, cfg)
	}
	modelCard, modelSpace := info.ReportsCard()
	if modelCard || card {
		sensor("sd_card", "SD Card", map[string]any{"device_class": "enum", "options": wyzeapi.CardStates})
	}
	if modelSpace || space {
		sensor("sd_card_used", "SD Card Used", map[string]any{"unit_of_measurement": "%", "state_class": "measurement"})
	} else if modelCard {
		d.remove("sensor", "sd_card_used")
	}
}

// addTutk registers what needs a local session.
func (d *haDevice) addTutk() {
	number := func(property, name string, top int) {
		d.addLive("number", property, name, map[string]any{
			"state_topic":        d.topic(property),
			"command_topic":      d.set(property),
			"min":                1,
			"max":                top,
			"entity_category":    categoryConfig,
			"enabled_by_default": false,
		})
	}
	number("bitrate", "Bitrate", 1000)
	number("fps", "FPS", 30)
	d.addLive("button", "take_photo", "Take Photo", map[string]any{
		"command_topic":      d.set("take_photo"),
		"payload_press":      "press",
		"enabled_by_default": false,
	})
}

// addGarageDoor registers the door as a cover, or as a sensor when
// set/garage_door is not allowed.
func (d *haDevice) addGarageDoor(allowed bool) {
	cfg := map[string]any{"state_topic": d.topic("garage_door")}
	kind, other := "cover", "binary_sensor"
	if allowed {
		cfg["command_topic"] = d.set("garage_door")
		cfg["device_class"] = "garage"
		cfg["payload_open"], cfg["payload_close"] = "open", "close"
		cfg["payload_stop"] = nil // no stop button
	} else {
		kind, other = other, kind
		cfg["device_class"] = "garage_door"
		cfg["payload_on"], cfg["payload_off"] = "open", "closed"
	}
	d.remove(other, "garage_door")
	d.add(kind, "garage_door", "Garage Door", cfg)
}

// arrows are the buttons that turn a pan camera by one step.
var arrows = []struct{ dir, label, icon string }{
	{"left", "Pan Left", "mdi:arrow-left"},
	{"right", "Pan Right", "mdi:arrow-right"},
	{"up", "Tilt Up", "mdi:arrow-up"},
	{"down", "Tilt Down", "mdi:arrow-down"},
}

// addPan registers the controls that turn the camera. home is the name of the
// button that sends it to its home position.
func (d *haDevice) addPan(home string) {
	// The waypoints of the camera, up to 4.
	d.addLive("select", "cruise_point", "Cruise Point", map[string]any{
		"state_topic":   d.topic("cruise_point"),
		"command_topic": d.set("cruise_point"),
		"options":       []string{"1", "2", "3", "4"},
	})
	d.addLive("button", "reset_rotation", home, map[string]any{
		"command_topic": d.set("reset_rotation"),
		"payload_press": "press",
	})
	for _, a := range arrows {
		d.addLive("button", "step_"+a.dir, a.label, map[string]any{
			"command_topic": d.set("rotary_step"),
			"payload_press": a.dir,
			"icon":          a.icon,
		})
	}
}
