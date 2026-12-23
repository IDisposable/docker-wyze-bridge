package wyzeapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Newer cameras take their cloud commands from Wyze's devicemgmt service.
// set_property and run_action reply with success and do nothing on them.
// Power, light, siren and battery are as in wyzeapy and jfarmer08/wyze-api.
const (
	DefaultDeviceMgmtAPI = "https://devicemgmt-service-beta.wyze.com/device-management/api"
	DefaultToggleAPI     = "https://ai-subscription-service-beta.wyzecam.com/v4/subscription-service"
)

// ErrNotSupported is a command that has no Wyze cloud call for the camera.
var ErrNotSupported = errors.New("the Wyze cloud has no such command for this camera")

// capability is a group of properties on a devicemgmt camera. The zero
// value is none.
type capability struct {
	name string
	iid  int
}

// deviceMgmtSpec is what one model has on the devicemgmt service.
type deviceMgmtSpec struct {
	light capability
	// lightBool: the light takes a JSON boolean. A string gets a success
	// reply and does nothing.
	lightBool bool
	siren     int // iid, 0 is none
	battery   int // iid, 0 is none
	restart   bool
	settings  map[string]cloudSetting // by the MQTT name
}

// cloudSetting is the property of a setting. It needs no iid.
type cloudSetting struct {
	group, prop string
	word        bool // takes "on", "off" or "auto"; else a JSON boolean
}

// newSettings lists the settings of one model. LED is the status light.
func newSettings(led cloudSetting, irLights bool) map[string]cloudSetting {
	m := map[string]cloudSetting{
		"night_vision":   {"camera", "night-shot", true},
		"motion_tagging": {"motion-detection", "motion-tag", false},
		"status_light":   led,
	}
	if irLights {
		m["irled"] = cloudSetting{"camera", "infrared-mode", false}
	}
	return m
}

var (
	spotlight5  = capability{"spotlight", 5}
	floodlight4 = capability{"floodlight", 4}
	ledOn       = cloudSetting{"indicator-light", "on", false}
	ledMode     = cloudSetting{"indicator-light", "mode", true}
)

// deviceMgmtModels are the cameras on the devicemgmt service.
var deviceMgmtModels = map[string]deviceMgmtSpec{
	"LD_CFP":  {light: floodlight4, siren: 7, restart: true, settings: newSettings(ledOn, false)},
	"AN_RSCW": {light: spotlight5, siren: 4, battery: 7, restart: true, settings: newSettings(ledMode, true)},
	"ME_WCO3": {light: spotlight5, lightBool: true, siren: 4, battery: 7, restart: true, settings: newSettings(ledMode, true)},
	"HL_PAN4": {light: spotlight5, siren: 4, restart: true, settings: newSettings(ledOn, true)},
	"HL_BCP":  {light: floodlight4, lightBool: true, restart: true, settings: newSettings(ledOn, true)},
	// OG (tested): a "floodlight" write gets a success reply and does
	// nothing.
	"GW_GC1": {light: spotlight5, siren: 4},
	"GW_GC2": {siren: 4},
}

// UsesDeviceMgmt says whether the camera's cloud settings are on the
// devicemgmt service, so P-id reads and writes do not reach it.
func (c CameraInfo) UsesDeviceMgmt() bool {
	_, ok := deviceMgmtModels[c.Model]
	return ok
}

// HasCloudLight says whether the camera has a light that the devicemgmt
// service switches.
func (c CameraInfo) HasCloudLight() bool {
	return deviceMgmtModels[c.Model].light.name != ""
}

// HasCloudSiren says whether the camera has a siren that the devicemgmt
// service switches.
func (c CameraInfo) HasCloudSiren() bool {
	return deviceMgmtModels[c.Model].siren != 0
}

// HasCloudReboot says whether the Wyze cloud can reboot the camera.
func (c CameraInfo) HasCloudReboot() bool {
	return !c.UsesDeviceMgmt() || deviceMgmtModels[c.Model].restart
}

// HasCloudSetting says whether SetDeviceSetting takes the setting for the
// camera: night_vision, irled, status_light or motion_tagging.
func (c CameraInfo) HasCloudSetting(name string) bool {
	_, ok := deviceMgmtModels[c.Model].settings[name]
	return ok
}

// SetDeviceSetting writes a setting of a devicemgmt camera: "on", "off", or
// "auto" for night vision.
func (c *Client) SetDeviceSetting(cam CameraInfo, name, value string) error {
	set, ok := deviceMgmtModels[cam.Model].settings[name]
	if !ok {
		return ErrNotSupported
	}
	var v any = value
	if !set.word {
		v = value == "on"
	}
	return c.deviceMgmtRun(cam, map[string]any{
		"name":       set.group,
		"properties": []any{map[string]any{"prop": set.prop, "value": v}},
	})
}

// GetDeviceSettings reads the settings that SetDeviceSetting writes. A
// setting that the camera does not report is absent.
func (c *Client) GetDeviceSettings(cam CameraInfo) (map[string]string, error) {
	settings := deviceMgmtModels[cam.Model].settings
	if len(settings) == 0 {
		return nil, ErrNotSupported
	}
	byGroup := map[string][]string{}
	for _, set := range settings {
		byGroup[set.group] = append(byGroup[set.group], set.prop)
	}
	var groups []any
	for _, name := range slices.Sorted(maps.Keys(byGroup)) {
		slices.Sort(byGroup[name])
		groups = append(groups, map[string]any{"name": name, "properties": byGroup[name]})
	}
	props, err := c.deviceMgmtGet(cam, groups)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for name, set := range settings {
		v := props[set.group][set.prop]
		if on := optBool(v); on != nil {
			out[name] = "off"
			if *on {
				out[name] = "on"
			}
		} else if set.word && v == "auto" {
			out[name] = "auto"
		}
	}
	return out, nil
}

// DeviceState is what the devicemgmt service says about a camera. nil is
// not reported.
type DeviceState struct {
	Power         *bool
	Notifications *bool
	Motion        *bool
	Siren         *bool
	Light         *bool
	Battery       *int // percent
}

// GetDeviceState reads the state of a devicemgmt camera. It asks only for
// the groups the model has: Wyze can refuse a whole request for one that
// the camera does not have.
func (c *Client) GetDeviceState(cam CameraInfo) (*DeviceState, error) {
	spec, ok := deviceMgmtModels[cam.Model]
	if !ok {
		return nil, ErrNotSupported
	}
	group := func(at capability, props ...string) map[string]any {
		return map[string]any{"iid": at.iid, "name": at.name, "properties": props}
	}
	groups := []any{
		group(capability{"iot-device", 1}, "iot-state", "iot-power", "push-switch"),
		group(capability{"camera", 2}, "motion-detect-recording"),
	}
	light := spec.light
	if light.name != "" {
		groups = append(groups, group(light, "on"))
	}
	if spec.siren != 0 {
		groups = append(groups, group(capability{"siren", spec.siren}, "state"))
	}
	if spec.battery != 0 {
		groups = append(groups, group(capability{"battery", spec.battery}, "battery-level"))
	}

	props, err := c.deviceMgmtGet(cam, groups)
	if err != nil {
		return nil, err
	}
	return &DeviceState{
		Power:         optBool(props["iot-device"]["iot-power"]),
		Notifications: optBool(props["iot-device"]["push-switch"]),
		Motion:        optBool(props["camera"]["motion-detect-recording"]),
		Siren:         optBool(props["siren"]["state"]),
		Light:         optBool(props[light.name]["on"]),
		Battery:       optInt(props["battery"], "battery-level"),
	}, nil
}

// deviceMgmtGet reads the properties of groups, by group name.
func (c *Client) deviceMgmtGet(cam CameraInfo, groups []any) (map[string]map[string]any, error) {
	resp, err := c.deviceMgmtPost(cam, "/device-property/get_iot_prop", groups)
	if err != nil {
		return nil, fmt.Errorf("get_iot_prop: %w", err)
	}
	props := map[string]map[string]any{}
	list, _ := resp["capabilities"].([]any)
	for _, item := range list {
		if g, ok := item.(map[string]any); ok {
			props[getString(g, "name")], _ = g["properties"].(map[string]any)
		}
	}
	return props, nil
}

// deviceMgmtAction runs a run_action key on a devicemgmt camera.
func (c *Client) deviceMgmtAction(cam CameraInfo, action string) error {
	switch action {
	case "power_on", "power_off":
		name := "wakeup"
		if action == "power_off" {
			name = "sleep"
		}
		return c.deviceMgmtRun(cam, map[string]any{
			"iid":       1,
			"name":      "iot-device",
			"functions": []any{map[string]any{"name": name, "in": map[string]any{"wakeup-live-view": "1"}}},
		})
	case "restart":
		if !cam.HasCloudReboot() {
			return ErrNotSupported
		}
		return c.deviceMgmtRun(cam, map[string]any{
			"name":      "iot-device",
			"functions": []any{map[string]any{"name": "restart", "in": map[string]any{}}},
		})
	case "siren_on", "siren_off":
		if !cam.HasCloudSiren() {
			return ErrNotSupported
		}
		return c.deviceMgmtRun(cam, map[string]any{
			"name":      "siren",
			"functions": []any{map[string]any{"name": strings.Replace(action, "_", "-", 1), "in": map[string]any{}}},
		})
	}
	return ErrNotSupported
}

// deviceMgmtSet writes the devicemgmt setting that takes the place of a
// P-id: P1 notifications, P1047 motion recording, P1056 light (1 on).
func (c *Client) deviceMgmtSet(cam CameraInfo, pid, pvalue string) error {
	on := pvalue == "1"
	switch pid {
	case "P1":
		return c.setToggle(cam, "cam_device_notify", "ge.push_switch", on)
	case "P1047":
		return c.setToggle(cam, "cam_event_recording", "ge.motion_detect_recording", on)
	case "P1001":
		// The motion toggle covers P1047 and P1001.
		return nil
	case "P1056":
		spec := deviceMgmtModels[cam.Model]
		if spec.light.name == "" {
			return ErrNotSupported
		}
		var value any = on
		if !spec.lightBool {
			value = oneZero(on)
		}
		return c.deviceMgmtRun(cam, map[string]any{
			"iid":        spec.light.iid,
			"name":       spec.light.name,
			"properties": []any{map[string]any{"prop": "on", "value": value}},
		})
	}
	return ErrNotSupported
}

func (c *Client) deviceMgmtRun(cam CameraInfo, group map[string]any) error {
	_, err := c.deviceMgmtPost(cam, "/action/run_action", []any{group})
	return err
}

// deviceMgmtPost sends one request to the devicemgmt service. It takes the
// access token and no signature.
func (c *Client) deviceMgmtPost(cam CameraInfo, path string, groups []any) (map[string]any, error) {
	return c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		return c.postJSON(c.DeviceMgmtURL+path, map[string]string{"authorization": auth.AccessToken}, map[string]any{
			"capabilities": groups,
			"nonce":        time.Now().UnixMilli(),
			"targetInfo":   map[string]any{"id": cam.MAC, "productModel": cam.Model, "type": "DEVICE"},
			// The OG refuses a command with no transaction id.
			"transactionId": strings.ReplaceAll(generatePhoneID(), "-", ""),
		})
	})
}

// setToggle writes one switch of the Wyze app's settings pages.
func (c *Client) setToggle(cam CameraInfo, page, toggle string, on bool) error {
	_, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		now := strconv.FormatInt(time.Now().UnixMilli(), 10)
		body, err := json.Marshal(map[string]any{
			"nonce": now,
			"data": []any{map[string]any{
				"device_id":       cam.MAC,
				"device_model":    cam.Model,
				"device_firmware": "1234567890", // any value is accepted
				"page_id":         []string{page},
				"toggle_update":   []any{map[string]any{"toggle_id": toggle, "toggle_status": oneZero(on)}},
			}},
		})
		if err != nil {
			return nil, err
		}
		headers := signPayloadHeaders(auth, "9319141212m2ik", string(body))
		headers["timestamp"] = now
		headers["requestid"] = md5HexOf(now)
		return c.sendRaw(http.MethodPut, c.ToggleURL+"/toggle-management", headers, string(body))
	})
	if err != nil {
		return fmt.Errorf("toggle-management: %w", err)
	}
	return nil
}

func oneZero(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

// optBool reads a switch that the cloud sends as a boolean, a number or a
// string; nil when it is absent or not a switch.
func optBool(v any) *bool {
	var on bool
	switch s := strings.ToLower(fmt.Sprint(v)); s {
	case "true", "1", "on", "siren-on":
		on = true
	case "false", "0", "off", "siren-off":
	default:
		return nil
	}
	return &on
}
