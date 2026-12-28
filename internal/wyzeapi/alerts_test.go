package wyzeapi

import (
	"maps"
	"testing"
)

func TestGetAlertSwitches(t *testing.T) {
	for _, tt := range []struct {
		model, reply string
		want         map[string]string
	}{
		{"GW_DBD", `{"code":1,"data":{"capabilities":[{"name":"iot-device","properties":{"push-switch":true}}]}}`,
			map[string]string{"notifications": "on"}},
		{"HL_PAN4", `{"code":1,"data":{"capabilities":[{"name":"iot-device","properties":{"push-switch":false}},{"name":"camera","properties":{"motion-detect-recording":true}}]}}`,
			map[string]string{"notifications": "off", "motion_detection": "on"}},
		{"HL_CAM4", `{"code":"1","data":{"property_list":[{"pid":"P1","value":"0"},{"pid":"P1047","value":"1"}]}}`,
			map[string]string{"notifications": "off", "motion_detection": "on"}},
		{"HL_CAM4", `{"code":"1","data":{"property_list":[{"pid":"P1067","value":"255"},{"pid":"P1069","value":"1"}]}}`,
			map[string]string{"spotlight_brightness": "100", "motion_light": "on"}},
		{"WVOD1", `{"code":"1","data":{"property_list":[{"pid":"P1","value":"1"},{"pid":"P1047","value":"1"},{"pid":"P1029","value":"0"}]}}`,
			map[string]string{"notifications": "on", "motion_detection": "off"}},
		{"HL_CAM4", `{"code":"1","data":{"property_list":[{"pid":"P1","value":"x"}]}}`, map[string]string{}},
	} {
		_, c := newDeviceMgmtServer(t, tt.reply)
		got, err := c.GetAlertSwitches(CameraInfo{Model: tt.model})
		if err != nil || !maps.Equal(got, tt.want) {
			t.Errorf("%s: %v, %v; want %v", tt.model, got, err, tt.want)
		}
	}
}
