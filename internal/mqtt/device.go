package mqtt

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// repoURL is the support link that Home Assistant shows for the entities.
const repoURL = "https://github.com/IDisposable/docker-wyze-bridge"

// haDevice collects the entities of one Home Assistant device. publish sends
// them in one discovery message.
type haDevice struct {
	c      *Client
	id     string // wyze_<MAC> or wyze_bridge: the start of each unique_id
	base   string // topic of the camera or the bridge
	device map[string]any
	// entities by component and suffix. One with only "p" removes the entity.
	entities map[string]map[string]any
}

func (c *Client) cameraDevice(name string, info wyzeapi.CameraInfo) *haDevice {
	return &haDevice{
		c:        c,
		id:       "wyze_" + info.MAC,
		base:     c.topic + "/" + name,
		entities: map[string]map[string]any{},
		device: map[string]any{
			"identifiers":  []string{"wyze_" + info.MAC},
			"name":         info.Nickname,
			"model":        info.Model,
			"manufacturer": "Wyze",
			"sw_version":   info.FWVersion,
		},
	}
}

func (c *Client) bridgeDevice() *haDevice {
	d := &haDevice{
		c:        c,
		id:       "wyze_bridge",
		base:     c.topic + "/bridge",
		entities: map[string]map[string]any{},
		device: map[string]any{
			"identifiers":  []string{"wyze_bridge"},
			"name":         "Wyze Bridge",
			"manufacturer": "IDisposable",
			"model":        "wyze-bridge-go",
		},
	}
	if c.status.version != "" {
		d.device["sw_version"] = c.status.version
	}
	return d
}

func (d *haDevice) topic(suffix string) string { return d.base + "/" + suffix }

func (d *haDevice) set(property string) string { return d.base + "/set/" + property }

// add registers an entity that works while the bridge runs. Home Assistant
// puts the device name before the name.
func (d *haDevice) add(component, suffix, name string, cfg map[string]any) {
	id := d.id
	cfg["name"] = nil // the name of the device alone
	if suffix != "" {
		id += "_" + suffix
	}
	if name != "" {
		cfg["name"] = name
	}
	cfg["p"], cfg["unique_id"], cfg["default_entity_id"] = component, id, EntityID(component, id)
	d.entities[entityKey(component, suffix)] = cfg
}

// addLive registers an entity that also needs the stream of the camera.
func (d *haDevice) addLive(component, suffix, name string, cfg map[string]any) {
	cfg["availability"] = []map[string]string{d.c.bridgeAvailability(), {
		"topic": d.topic("state"), "payload_available": "connected", "payload_not_available": "disconnected",
	}}
	cfg["availability_mode"] = "all"
	d.add(component, suffix, name, cfg)
}

// addWhen is addLive for an entity that needs the stream, else add.
func (d *haDevice) addWhen(live bool, component, suffix, name string, cfg map[string]any) {
	if live {
		d.addLive(component, suffix, name, cfg)
		return
	}
	d.add(component, suffix, name, cfg)
}

// remove takes an entity out of Home Assistant.
func (d *haDevice) remove(component, suffix string) {
	d.entities[entityKey(component, suffix)] = map[string]any{"p": component}
}

func entityKey(component, suffix string) string {
	return strings.TrimSuffix(component+"_"+suffix, "_")
}

func (c *Client) bridgeAvailability() map[string]string {
	return map[string]string{"topic": c.topic + "/bridge/state", "payload_available": "online", "payload_not_available": "offline"}
}

func (c *Client) deviceTopic(id string) string {
	return fmt.Sprintf("%s/device/%s/config", c.dtopic, id)
}

func (d *haDevice) publish() {
	origin := map[string]any{"name": "docker-wyze-bridge", "support_url": repoURL}
	if d.c.status.version != "" {
		origin["sw_version"] = d.c.status.version
	}
	data, err := json.Marshal(map[string]any{
		"dev":          d.device,
		"o":            origin,
		"availability": []map[string]string{d.c.bridgeAvailability()},
		"cmps":         d.entities,
	})
	if err != nil {
		d.c.log.Error().Err(err).Str("device", d.id).Msg("failed to marshal discovery config")
		return
	}
	d.c.publish(d.c.deviceTopic(d.id), string(data), true)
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
