package wyzeapi

import (
	"errors"
	"slices"
	"testing"
)

func TestQuickReplies(t *testing.T) {
	three := quickReplies[:3]
	for _, tt := range []struct {
		model, firmware string
		want            []string
		cloud, gwell    bool
	}{
		{"WYZEDB3", "", three, true, false},
		{"HL_DB2", "", three, true, false},
		{"ME_DB1", "", three, true, false},
		{"GW_DBD", "", quickReplies, false, true},
		{"GW_BE1", "1.0.77", three, false, true},
		{"GW_BE1", "1.0.63", nil, false, false},
		{"HL_CAM4", "", nil, false, false},
		{"GW_NEW", "", nil, false, false},
	} {
		cam := CameraInfo{Model: tt.model, FWVersion: tt.firmware}
		if got := cam.QuickReplies(); !slices.Equal(got, tt.want) {
			t.Errorf("%s %s: %v, want %v", tt.model, tt.firmware, got, tt.want)
		}
		if got := cam.HasCloudSetting("quick_reply"); got != tt.cloud {
			t.Errorf("%s %s: cloud %v", tt.model, tt.firmware, got)
		}
		if got := cam.HasGwellSetting("quick_reply"); got != tt.gwell {
			t.Errorf("%s %s: Gwell %v", tt.model, tt.firmware, got)
		}
	}
}

func TestQuickReplyAction(t *testing.T) {
	s, c := newDeviceMgmtServer(t, `{"code":"1","data":{}}`)
	cam := CameraInfo{MAC: "AABB", Model: "WYZEDB3"}
	if err := c.SetDeviceSetting(cam, "quick_reply", "coming"); err != nil {
		t.Fatal(err)
	}
	if s.body["action_key"] != "quick_response_message" || s.body["instance_id"] != "AABB" || compactJSON(t, s.body["action_params"]) != `{"message_id":2}` {
		t.Errorf("sent %s", compactJSON(t, s.body))
	}
	calls := s.calls
	for _, reply := range []string{"tone", ""} {
		if err := c.SetDeviceSetting(cam, "quick_reply", reply); err == nil {
			t.Errorf("the doorbell takes %q", reply)
		}
	}
	if err := c.SetDeviceSetting(CameraInfo{Model: "HL_CAM4"}, "quick_reply", "help"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("V4: %v", err)
	}
	if s.calls != calls {
		t.Error("a bad reply went to the service")
	}
}

// The state of these models is not on the devicemgmt service.
func TestExtraSettings(t *testing.T) {
	const old, shared = "4.53.5.9999", "4.53.6.0736"
	for _, tt := range []struct {
		model, firmware string
		read            bool
		has, not        []string
	}{
		{"HL_BC", "", true, []string{"warning_sound", "warning_tone", "warning_interval"}, []string{"ring_chime", "bulb"}},
		{"HL_CFL2", shared, true, []string{"warning_sound", "warning_tone", "warning_interval"}, []string{"ring_chime"}},
		{"HL_CFL2", old, false, nil, []string{"warning_sound"}},
		{"HL_CFL2", "", false, nil, []string{"warning_sound"}},
		{"HL_PAN3", "", false, []string{"ring_chime"}, []string{"warning_sound"}},
		{"WYZE_CAKP2JFUS", "", false, []string{"ring_chime"}, nil},
		{"GW_WC", "", false, []string{"ring_chime"}, nil},
	} {
		cam := CameraInfo{Model: tt.model, FWVersion: tt.firmware}
		if cam.HasCloudSettings() != tt.read {
			t.Errorf("%s %s: HasCloudSettings is not %v", tt.model, tt.firmware, tt.read)
		}
		for _, name := range tt.has {
			if !cam.HasCloudSetting(name) {
				t.Errorf("%s %s has no %s", tt.model, tt.firmware, name)
			}
		}
		for _, name := range tt.not {
			if cam.HasCloudSetting(name) {
				t.Errorf("%s %s has %s", tt.model, tt.firmware, name)
			}
		}
	}
}

func TestGetAlertSwitchesWithSettings(t *testing.T) {
	s, c := newDeviceMgmtServer(t, `{"code":"1","data":{"property_list":[{"pid":"P1","value":"1"}],
		"capabilities":[{"name":"motion-detection","properties":{"motion-warning-switch":true,"motion-warning-interval":0}}]}}`)
	got, err := c.GetAlertSwitches(CameraInfo{Model: "HL_BC"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"notifications":"on","warning_interval":"10","warning_sound":"on"}`; compactJSON(t, got) != want {
		t.Errorf("got %s, want %s", compactJSON(t, got), want)
	}
	if s.calls != 2 {
		t.Errorf("%d requests, want 2", s.calls)
	}
}
