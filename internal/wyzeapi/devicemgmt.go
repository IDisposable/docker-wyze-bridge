package wyzeapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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

func errBadSetting(name, value string) error {
	return fmt.Errorf("%s does not take %q", name, value)
}

// capability is a group of properties on a devicemgmt camera. The zero
// value is none.
type capability struct {
	name string
	iid  int
}

// deviceMgmtSpec is what one model has on the devicemgmt service.
type deviceMgmtSpec struct {
	device int // iid of iot-device
	// noPower: the camera has no iot-power to read.
	noPower bool
	camera  int // iid of the group with motion-detect-recording, 0 is none
	light   capability
	// lightBool: the light takes a JSON boolean. A string gets a success
	// reply and does nothing.
	lightBool bool
	siren     int // iid, 0 is none
	battery   int // iid, 0 is none
	card      cardProps
	settings  settingSet
}

func spotlight(iid int) capability  { return capability{"spotlight", iid} }
func floodlight(iid int) capability { return capability{"floodlight", iid} }

// deviceMgmtModels are the cameras on the devicemgmt service. An iid is
// the model's own.
var deviceMgmtModels = map[string]deviceMgmtSpec{
	"LD_CFP":  {device: 1, camera: 2, light: floodlight(4), siren: 7, card: cardSpace, settings: newSettings(ledOn, rotation, warnings, lightSettings("floodlight", "flash-with-siren"), motionLight("floodlight", "motion-activate-light-switch", "light-on-duration"), ambientLight("ambient-light-switch", "ambient-light-brightness"))},
	"AN_RSCW": {device: 1, camera: 2, light: spotlight(5), siren: 4, battery: 7, card: cardSpace, settings: baseSettings(ledMode, irLights, wdr, powerSaving, lightBrightness("spotlight"), lightFor, settingSet{"motion_light": {group: "spotlight", prop: "motion-activate-light-switch"}})},
	"ME_WCO3": {device: 13, camera: 3, light: spotlight(21), lightBool: true, siren: 18, battery: 2, card: cardSpace | cardStatus,
		settings: newSettings(ledMode, irLights, nightTrigger, wdr, rotation, warnings, powerSaving, aiTrack, panScan, panSpeed("camera-position"), lightSettings("spotlight", "flash-at-siren"), lightFor, motionLight("spotlight", "motion-activate-light-switch", "lighting-time"), ambientLight("ambient-enabled", "ambient-brightness"), soundAlarm, soundSensitivity("sound-detection", "sensitivity"))},
	"ME_DB1": {device: 3, noPower: true, camera: 1, siren: 9, battery: 4, card: cardSpace | cardStatus, settings: newSettings(ledMode, irLights, wdr, warnings, powerSaving, volume, quickReply, chime, houseChime)},
	"ME_BTC": {device: 8, camera: 3, light: spotlight(12), lightBool: true, battery: 2, card: cardStatus,
		settings: newSettings(ledMode, irLights, rotation, warnings, powerSaving, chime, lightSettings("spotlight", "flash-at-siren"), motionLight("spotlight", "motion-activate-light-switch", "lighting-time"))},
	"HL_PAN4": {device: 10, camera: 3, light: spotlight(15), lightBool: true, siren: 13, card: cardStatus,
		settings: newSettings(ledOn, irLights, nightTrigger, rotation, warnings, chime, tracking, panScan, panSpeed("camera-position"), lightSettings("spotlight", "flash-at-siren"), lightFor, motionLight("spotlight", "motion-activate-light-switch", "lighting-time"), soundAlarm, soundSensitivity("sound-detection", "sensitivity"))},
	// Only the live session switches the siren of these three.
	"HL_BCP": {device: 6, camera: 2, light: floodlight(5), lightBool: true, card: cardStatus,
		settings: newSettings(ledOn, irLights, nightTrigger, rotation, warnings, chime, tracking, panScan, panSpeed("camera-pnt"), bulb, lightSettings("floodlight", "flash-with-siren"), motionLight("floodlight", "motion-trigger", "lighting-time"), soundSensitivity("motion-detection", "sensitivity-sound"))},
	"HL_CAM4B": {device: 8, camera: 2, light: spotlight(12), lightBool: true, card: cardStatus,
		settings: newSettings(ledOn, irLights, nightTrigger, rotation, warnings, chime, lightSettings("spotlight", "flash-at-siren"), motionLightTime("spotlight", "lighting-time"))},
	"HL_BC2": {device: 6, camera: 3, light: floodlight(12), lightBool: true, card: cardStatus,
		settings: newSettings(ledOn, irLights, nightTrigger, wdr, rotation, warnings, volume, bulb, lightSettings("floodlight", "flash-with-siren"))},
	// OG (tested): a "floodlight" write gets a success reply and does
	// nothing.
	"GW_GC1":  {device: 3, camera: 1, light: spotlight(7), siren: 6, card: cardState, settings: mergeSettings(warnings, chime)},
	"GW_GC2":  {device: 3, camera: 1, siren: 6, card: cardSpace, settings: mergeSettings(warnings, chime)},
	"GW_GC1B": {device: 3, camera: 1, siren: 8, card: cardSpace, settings: chime},
	"GW_OG2": {device: 6, camera: 2, light: spotlight(10), lightBool: true, siren: 9, card: cardSpace,
		settings: mergeSettings(wdr, warnings, chime, soundSensitivity("motion-detection", "sensitivity-sound"), lightSettings("spotlight", "flash-at-siren"), motionLight("spotlight", "motion-activate-light-switch", "lighting-time"))},
	"GW_WBDC":  {device: 6, camera: 2, siren: 9, card: cardSpace, settings: mergeSettings(wdr, warnings, chime, volume, soundSensitivity("motion-detection", "sensitivity-sound"))},
	"GW_WC":    {device: 5, camera: 1, siren: 8, card: cardSpace, settings: chime},
	"GW_PANOG": {device: 7, camera: 2, siren: 10, card: cardSpace, settings: mergeSettings(warnings, chime)},
	"GW_DUO":   {device: 3, camera: 1, light: spotlight(8), lightBool: true, siren: 7, card: cardSpace, settings: warningSwitch},
	"GW_DBD":   {device: 3, battery: 6, card: cardSpace, settings: mergeSettings(warningSwitch, powerSaving)},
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

// GetDeviceState reads the state of a devicemgmt camera.
func (c *Client) GetDeviceState(cam CameraInfo) (*DeviceState, error) {
	spec, ok := deviceMgmtModels[cam.Model]
	if !ok {
		return nil, ErrNotSupported
	}
	var props []deviceProp
	iids := map[string]int{}
	ask := func(at capability, names ...string) {
		if at.iid == 0 {
			return
		}
		iids[at.name] = at.iid
		for _, name := range names {
			props = append(props, deviceProp{at.name, name})
		}
	}
	ask(capability{"iot-device", spec.device}, "iot-state", "push-switch")
	if !spec.noPower {
		ask(capability{"iot-device", spec.device}, "iot-power")
	}
	ask(capability{"camera", spec.camera}, "motion-detect-recording")
	ask(spec.light, "on")
	ask(capability{"siren", spec.siren}, "state")
	ask(capability{"battery", spec.battery}, "battery-level")

	got, err := c.readProps(cam, props, iids)
	if err != nil {
		return nil, err
	}
	return &DeviceState{
		Power:         optBool(got[deviceProp{"iot-device", "iot-power"}]),
		Notifications: optBool(got[deviceProp{"iot-device", "push-switch"}]),
		Motion:        optBool(got[deviceProp{"camera", "motion-detect-recording"}]),
		Siren:         optBool(got[deviceProp{"siren", "state"}]),
		Light:         optBool(got[deviceProp{spec.light.name, "on"}]),
		Battery:       asInt(got[deviceProp{"battery", "battery-level"}]),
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
			"iid":       deviceMgmtModels[cam.Model].device,
			"name":      "iot-device",
			"functions": []any{map[string]any{"name": name, "in": map[string]any{"wakeup-live-view": "1"}}},
		})
	case "restart":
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
	resp, err := c.deviceMgmtPost(cam, "/action/run_action", []any{group})
	if err != nil {
		return err
	}
	// A refused command is in the result list of a reply that is a success.
	list, _ := resp["resultList"].([]any)
	for _, item := range list {
		if r, ok := item.(map[string]any); ok && fmt.Sprint(r["code"]) != "1" && getString(r, "msg") != "" {
			return fmt.Errorf("run_action %v: %s", group["name"], getString(r, "msg"))
		}
	}
	return nil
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

// setToggle writes one switch of the toggle-management service.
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
