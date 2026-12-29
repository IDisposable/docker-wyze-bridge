package wyzeapi

import "maps"

// GetAlertSwitches reads the notifications and motion_detection switches of a
// camera from the Wyze cloud, as "on" or "off". A camera with its state in the
// property list also gives its PropSettings and its devicemgmt settings.
// What the cloud does not report is absent.
func (c *Client) GetAlertSwitches(cam CameraInfo) (map[string]string, error) {
	out := map[string]string{}
	put := func(name string, on *bool) {
		if on != nil {
			out[name] = "off"
			if *on {
				out[name] = "on"
			}
		}
	}
	if cam.UsesDeviceMgmt() {
		state, err := c.GetDeviceState(cam)
		if err != nil {
			return nil, err
		}
		put("notifications", state.Notifications)
		put("motion_detection", state.Motion)
		return out, nil
	}
	props, err := c.GetPropertyList(cam)
	if err != nil {
		return nil, err
	}
	put("notifications", zeroOne(props["P1"]))
	put("motion_detection", zeroOne(props[cam.MotionPID()]))
	maps.Copy(out, cam.PropSettings(props))
	if cam.HasCloudSettings() {
		more, err := c.GetDeviceSettings(cam)
		maps.Copy(out, more)
		return out, err
	}
	return out, nil
}

// MotionPID is the property of the motion detection switch: 1 on, 0 off.
func (c CameraInfo) MotionPID() string {
	if c.Model == "WVOD1" || c.Model == "HL_WCO2" {
		return "P1029"
	}
	return "P1047"
}

func zeroOne(v string) *bool {
	if v != "0" && v != "1" {
		return nil
	}
	on := v == "1"
	return &on
}
