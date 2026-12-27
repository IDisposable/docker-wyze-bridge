package wyzeapi

// HardwareState is what the devicemgmt service says about the hardware of a
// camera. nil is not reported.
type HardwareState struct {
	Charging *bool
	// PowerSource is 0 to 4. The meaning of the numbers is not known.
	PowerSource *int
}

// HasHardwareState says whether GetHardwareState reads something for the
// camera.
func (c CameraInfo) HasHardwareState() bool {
	return c.ReportsCharging()
}

// ReportsCharging says whether the camera's hardware state has Charging.
func (c CameraInfo) ReportsCharging() bool {
	return deviceMgmtModels[c.Model].battery != 0
}

// GetHardwareState reads the HardwareState of a devicemgmt camera.
func (c *Client) GetHardwareState(cam CameraInfo) (*HardwareState, error) {
	if !cam.HasHardwareState() {
		return nil, ErrNotSupported
	}
	charging, source := deviceProp{"battery", "charging-status"}, deviceProp{"battery", "power-source"}
	got, err := c.readProps(cam, []deviceProp{charging, source})
	if err != nil {
		return nil, err
	}
	return &HardwareState{
		Charging:    optBool(got[charging]),
		PowerSource: asInt(got[source]),
	}, nil
}
