package mqtt

import (
	"fmt"
	"strings"

	paho "github.com/eclipse/paho.mqtt.golang"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

// subscribeCommands subscribes to all camera command topics.
func (c *Client) subscribeCommands() {
	// Subscribe to wildcard for all cameras
	pattern := fmt.Sprintf("%s/+/set/#", c.topic)
	c.subscribe(pattern, c.handleSetCommand)

	statePattern := fmt.Sprintf("%s/+/state/set", c.topic)
	c.subscribe(statePattern, c.handleStateCommand)

	powerPattern := fmt.Sprintf("%s/+/power/set", c.topic)
	c.subscribe(powerPattern, c.handlePowerCommand)

	snapPattern := fmt.Sprintf("%s/+/snapshot/take", c.topic)
	c.subscribe(snapPattern, c.handleSnapshotCommand)

	restartPattern := fmt.Sprintf("%s/+/stream/restart", c.topic)
	c.subscribe(restartPattern, c.handleRestartCommand)

	recordPattern := fmt.Sprintf("%s/+/record/set", c.topic)
	c.subscribe(recordPattern, c.handleRecordCommand)

	getPattern := fmt.Sprintf("%s/+/+/get", c.topic)
	c.subscribe(getPattern, func(_ paho.Client, msg paho.Message) {
		parts := strings.Split(msg.Topic(), "/")
		if len(parts) < 4 || parts[len(parts)-3] == "bridge" {
			return
		}
		c.handleGetCommand(parts[len(parts)-3], parts[len(parts)-2])
	})

	// The birth topic is a setting of its own in Home Assistant, and does not
	// follow the discovery prefix.
	c.subscribe("homeassistant/status", c.handleBirth)
	if c.dtopic != "homeassistant" {
		c.subscribe(c.dtopic+"/status", c.handleBirth)
	}

	discoverTopic := fmt.Sprintf("%s/bridge/discover/set", c.topic)
	c.subscribe(discoverTopic, c.handleDiscoverCommand)

	for _, sc := range c.status.sidecars {
		if sc.restart != nil {
			c.subscribe(fmt.Sprintf("%s/bridge/%s/restart", c.topic, sc.name), func(paho.Client, paho.Message) {
				c.restartSidecar(sc)
			})
		}
	}

	c.log.Debug().Str("pattern", pattern).Msg("subscribed to command topics")
}

// handleSetCommand handles set/{property} commands.
func (c *Client) handleSetCommand(_ paho.Client, msg paho.Message) {
	parts := strings.Split(msg.Topic(), "/")
	// Expected: {topic}/{cam}/set/{property}
	if len(parts) < 4 {
		return
	}

	camName := parts[len(parts)-3]
	property := parts[len(parts)-1]
	value := string(msg.Payload())

	c.log.Debug().
		Str("cam", camName).
		Str("property", property).
		Str("value", value).
		Msg("MQTT command received")
	if (property == "garage_door" || camcmd.Press(property)) && msg.Retained() {
		// The broker sends it again at each connect.
		c.log.Warn().Str("cam", camName).Str("property", property).Msg("this command is ignored when it is retained; send it with no retain flag")
		return
	}
	c.dispatchSet(camName, property, value)
}

// dispatchSet runs a set/{property} command for camName.
func (c *Client) dispatchSet(camName, property, value string) {
	cam := c.camMgr.GetCamera(camName)
	if cam == nil {
		c.log.Warn().Str("cam", camName).Msg("unknown camera in MQTT command")
		return
	}

	// Slow commands run on the camera's ordered queue so the MQTT message
	// handler does not block and commands keep their arrival order.
	switch property {
	case "quality":
		if value == "hd" || value == "sd" {
			c.runOrdered(camName, func() {
				if _, err := c.camMgr.SetQuality(c.rootCtx, camName, value); err != nil {
					c.log.Error().Err(err).Str("cam", camName).Msg("quality change failed")
				} else {
					c.publish(fmt.Sprintf("%s/%s/quality", c.topic, camName), value, true)
				}
			})
		}
	case "audio":
		on, ok := camcmd.ParseSwitch(value)
		if !ok {
			c.rejectPayload(camName, property, value)
			return
		}
		c.runOrdered(camName, func() {
			if err := c.camMgr.SetAudio(c.rootCtx, camName, on); err != nil {
				c.log.Error().Err(err).Str("cam", camName).Msg("audio change failed")
				return
			}
			c.publish(fmt.Sprintf("%s/%s/audio", c.topic, camName), onOffWord(cam.GetAudioOn()), true)
		})
	case "alarm", "siren":
		if !c.sirenEnabled {
			c.log.Warn().Str("cam", camName).Msg("set/alarm ignored; set SIREN_ENABLED=true to allow it")
			return
		}
		c.applySetting(camName, cam, "siren", "alarm", value)
	case "garage_door":
		if !c.garageDoor {
			c.log.Warn().Str("cam", camName).Msg("set/garage_door ignored; set GARAGE_ENABLED=true to allow it")
			return
		}
		c.applySetting(camName, cam, property, property, value)
	case "take_photo",
		"cruise_point", "cruise_points",
		"rotary_action", "rotary_step", "rotary_degree", "ptz_position", "reset_rotation":
		c.runOrdered(camName, func() { c.applyTutkSet(camName, cam, property, value) })
	case "motion_tracking", "pan_cruise", "pan_speed":
		if !cam.GetInfo().IsPanCam() {
			c.log.Warn().Str("cam", camName).Msg(property + " is only for pan cameras")
			return
		}
		c.applySetting(camName, cam, property, property, value)
	default:
		if catalogSetting(property) {
			c.applySetting(camName, cam, property, property, value)
		}
	}
}

// handleStateCommand handles <topic>/<cam>/state/set commands.
func (c *Client) handleStateCommand(_ paho.Client, msg paho.Message) {
	parts := strings.Split(msg.Topic(), "/")
	if len(parts) < 4 {
		return
	}
	camName := parts[len(parts)-3]
	payload := strings.ToLower(strings.TrimSpace(string(msg.Payload())))

	if c.camMgr.GetCamera(camName) == nil {
		c.log.Warn().Str("cam", camName).Msg("unknown camera in MQTT state command")
		return
	}

	switch payload {
	case "start", "on", "1", "true":
		safe.Go(safe.Name{"start", camName}, func() { c.camMgr.StartStream(c.rootCtx, camName) })
	case "stop", "off", "0", "2", "false":
		safe.Go(safe.Name{"stop", camName}, func() { c.camMgr.StopStream(c.rootCtx, camName) })
	default:
		c.log.Warn().Str("cam", camName).Str("payload", payload).Msg("invalid MQTT state command payload")
	}
}

// handlePowerCommand handles <topic>/<cam>/power/set commands.
func (c *Client) handlePowerCommand(_ paho.Client, msg paho.Message) {
	parts := strings.Split(msg.Topic(), "/")
	if len(parts) < 4 {
		return
	}
	camName := parts[len(parts)-3]
	payload := strings.ToLower(strings.TrimSpace(string(msg.Payload())))

	cam := c.camMgr.GetCamera(camName)
	if cam == nil {
		c.log.Warn().Str("cam", camName).Msg("unknown camera in MQTT power command")
		return
	}

	switch payload {
	case "on", "start", "1", "true":
		c.runOrdered(camName, func() {
			c.cloudPower(cam, "on")
			c.camMgr.StartStream(c.rootCtx, camName)
		})
	case "off", "stop", "0", "2", "false":
		c.runOrdered(camName, func() {
			c.cloudPower(cam, "off")
			c.camMgr.PowerOffStream(c.rootCtx, camName)
		})
	case "restart":

		safe.Go(safe.Name{"restart", camName}, func() { c.camMgr.RestartStream(c.rootCtx, camName) })
		if c.wyzeAPI != nil {
			info := cam.GetInfo()
			safe.Go(safe.Name{"power restart", camName}, func() {
				if err := c.wyzeAPI.RunAction(info, "restart"); err != nil {
					c.log.Error().Err(err).Str("cam", camName).Msg("power restart command failed")
				}
			})
		}
	default:
		c.log.Warn().Str("cam", camName).Str("payload", payload).Msg("invalid MQTT power command payload")
	}
}

// handleSnapshotCommand handles snapshot/take commands.
func (c *Client) handleSnapshotCommand(_ paho.Client, msg paho.Message) {
	parts := strings.Split(msg.Topic(), "/")
	if len(parts) < 3 {
		return
	}
	camName := parts[len(parts)-3]
	c.log.Info().Str("cam", camName).Msg("snapshot requested via MQTT")
	if c.onSnapshot != nil {
		safe.Go(safe.Name{"snapshot", camName}, func() { c.onSnapshot(c.rootCtx, camName) })
	}
}

// handleRestartCommand handles stream/restart commands.
func (c *Client) handleRestartCommand(_ paho.Client, msg paho.Message) {
	parts := strings.Split(msg.Topic(), "/")
	if len(parts) < 3 {
		return
	}
	camName := parts[len(parts)-3]
	c.log.Info().Str("cam", camName).Msg("stream restart requested via MQTT")
	safe.Go(safe.Name{"restart", camName}, func() { c.camMgr.RestartStream(c.rootCtx, camName) })
}

// handleRecordCommand handles <topic>/<cam>/record/set commands.
// Payload semantics match HA's switch component: "start" / "ON" / "1" /
// "true" starts recording, any other payload stops it. Both REST and
// MQTT paths end up in recording.Manager.Start/Stop — idempotent.
func (c *Client) handleRecordCommand(_ paho.Client, msg paho.Message) {
	parts := strings.Split(msg.Topic(), "/")
	// Expected: {topic}/{cam}/record/set
	if len(parts) < 4 {
		return
	}
	camName := parts[len(parts)-3]
	payload := strings.ToLower(strings.TrimSpace(string(msg.Payload())))

	var action string
	switch payload {
	case "start", "on", "1", "true":
		action = "start"
	default:
		action = "stop"
	}

	c.log.Info().Str("cam", camName).Str("action", action).Msg("record command received via MQTT")
	if c.camMgr.GetCamera(camName) == nil {
		c.log.Warn().Str("cam", camName).Msg("unknown camera in MQTT record command")
		return
	}
	if c.onRecord != nil {
		safe.Go(safe.Name{"record", camName}, func() { c.onRecord(c.rootCtx, camName, action) })
	}
}

// handleDiscoverCommand handles the bridge-wide rediscovery trigger.
// Any non-empty payload kicks off a discovery + reconnect pass (HA
// button entities fire "PRESS" which we treat as "run it").
func (c *Client) handleDiscoverCommand(_ paho.Client, _ paho.Message) {
	c.log.Info().Msg("bridge rediscovery requested via MQTT")
	if c.onDiscover != nil {
		safe.Go("discover", func() { c.onDiscover(c.rootCtx) })
	}
}

// restartSidecar runs the sidecar's restart on its own goroutine.
func (c *Client) restartSidecar(sc sidecar) {
	c.log.Info().Str("sidecar", sc.name).Msg("sidecar restart requested via MQTT")
	safe.Go(safe.Name{"restart", sc.name}, func() {
		if err := sc.restart(); err != nil {
			c.log.Warn().Err(err).Str("sidecar", sc.name).Msg("sidecar restart failed")
		}
	})
}

// cloudPower turns the camera on or off with the Wyze cloud power_on /
// power_off action.
func (c *Client) cloudPower(cam *camera.Camera, power string) {
	if c.wyzeAPI == nil {
		return
	}
	if err := c.wyzeAPI.RunAction(cam.GetInfo(), "power_"+power); err != nil {
		c.log.Error().Err(err).Str("cam", cam.Name()).Str("power", power).Msg("power command failed")
		if current := cam.GetInfo().Power; current != "" {
			c.PublishPower(cam.Name(), current)
		}
		return
	}
	cam.SetPower(power)
	c.noteCloudSet(cam.Name())
	c.PublishPower(cam.Name(), power)
}
