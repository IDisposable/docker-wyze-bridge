package wyzeapi

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// deviceMgmtServer replies reply to every request and records the last one.
type deviceMgmtServer struct {
	*httptest.Server
	reply  string
	calls  int
	method string
	path   string
	header http.Header
	raw    string
	body   map[string]any
}

func newDeviceMgmtServer(t *testing.T, reply string) (*deviceMgmtServer, *Client) {
	t.Helper()
	s := &deviceMgmtServer{reply: reply}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.calls++
		s.method, s.path, s.header, s.raw, s.body = r.Method, r.URL.Path, r.Header, string(b), nil
		json.Unmarshal(b, &s.body)
		io.WriteString(w, s.reply)
	}))
	t.Cleanup(s.Close)
	c := authTestClient(s.URL)
	c.DeviceMgmtURL, c.ToggleURL = s.URL+"/dm", s.URL+"/sub"
	c.SetAuth(&AuthState{AccessToken: "tok", PhoneID: "ph", ExpiresAt: time.Now().Add(time.Hour)})
	return s, c
}

func compactJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDeviceMgmtCommands(t *testing.T) {
	s, c := newDeviceMgmtServer(t, `{"code":1,"data":{}}`)
	action := func(a string) func(CameraInfo) error {
		return func(cam CameraInfo) error { return c.RunAction(cam, a) }
	}
	light := func(v string) func(CameraInfo) error {
		return func(cam CameraInfo) error { return c.SetProperty(cam, "P1056", v) }
	}
	setting := func(name, v string) func(CameraInfo) error {
		return func(cam CameraInfo) error { return c.SetDeviceSetting(cam, name, v) }
	}
	for _, tt := range []struct {
		name, model string
		run         func(CameraInfo) error
		want        string // JSON of the one capability
	}{
		{"on", "HL_PAN4", action("power_on"), `{"functions":[{"in":{"wakeup-live-view":"1"},"name":"wakeup"}],"iid":10,"name":"iot-device"}`},
		{"off", "GW_GC1", action("power_off"), `{"functions":[{"in":{"wakeup-live-view":"1"},"name":"sleep"}],"iid":3,"name":"iot-device"}`},
		{"siren", "LD_CFP", action("siren_on"), `{"functions":[{"in":{},"name":"siren-on"}],"name":"siren"}`},
		{"spotlight", "AN_RSCW", light("1"), `{"iid":5,"name":"spotlight","properties":[{"prop":"on","value":"1"}]}`},
		{"OG spotlight", "GW_GC1", light("1"), `{"iid":7,"name":"spotlight","properties":[{"prop":"on","value":"1"}]}`},
		{"floodlight", "LD_CFP", light("2"), `{"iid":4,"name":"floodlight","properties":[{"prop":"on","value":"0"}]}`},
		{"boolean light", "HL_BCP", light("1"), `{"iid":5,"name":"floodlight","properties":[{"prop":"on","value":true}]}`},
		{"boolean spotlight", "ME_WCO3", light("2"), `{"iid":21,"name":"spotlight","properties":[{"prop":"on","value":false}]}`},
		{"restart", "HL_PAN4", action("restart"), `{"functions":[{"in":{},"name":"restart"}],"name":"iot-device"}`},
		{"night vision", "LD_CFP", setting("night_vision", "auto"), `{"name":"camera","properties":[{"prop":"night-shot","value":"auto"}]}`},
		{"IR lights", "AN_RSCW", setting("irled", "off"), `{"name":"camera","properties":[{"prop":"infrared-mode","value":false}]}`},
		{"status light", "HL_BCP", setting("status_light", "on"), `{"name":"indicator-light","properties":[{"prop":"on","value":true}]}`},
		{"status light mode", "ME_WCO3", setting("status_light", "on"), `{"name":"indicator-light","properties":[{"prop":"mode","value":"on"}]}`},
		{"night trigger", "HL_PAN4", setting("night_trigger", "dusk"), `{"name":"camera","properties":[{"prop":"night-shot-condition","value":"dusk"}]}`},
		{"motion tagging", "HL_PAN4", setting("motion_tagging", "on"), `{"name":"motion-detection","properties":[{"prop":"motion-tag","value":true}]}`},
	} {
		if err := tt.run(CameraInfo{MAC: "AABB", Model: tt.model}); err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if s.path != "/dm/action/run_action" || s.header.Get("Authorization") != "tok" {
			t.Errorf("%s: path %q, authorization %q", tt.name, s.path, s.header.Get("Authorization"))
		}
		if got := compactJSON(t, s.body["capabilities"]); got != "["+tt.want+"]" {
			t.Errorf("%s: capabilities %s\nwant [%s]", tt.name, got, tt.want)
		}
		if got := compactJSON(t, s.body["targetInfo"]); got != `{"id":"AABB","productModel":"`+tt.model+`","type":"DEVICE"}` {
			t.Errorf("%s: target %s", tt.name, got)
		}
		if id, _ := s.body["transactionId"].(string); len(id) != 32 {
			t.Errorf("%s: transactionId %q", tt.name, id)
		}
	}
}

func TestDeviceMgmtNotSupported(t *testing.T) {
	s, c := newDeviceMgmtServer(t, `{"code":1,"data":{}}`)
	for name, err := range map[string]error{

		"OG setting":    c.SetDeviceSetting(CameraInfo{Model: "GW_GC1"}, "night_vision", "on"),
		"IR lights":     c.SetDeviceSetting(CameraInfo{Model: "LD_CFP"}, "irled", "on"),
		"night trigger": c.SetDeviceSetting(CameraInfo{Model: "ME_DB1"}, "night_trigger", "dusk"),
		"classic":       c.SetDeviceSetting(CameraInfo{Model: "HL_CAM4"}, "night_vision", "on"),
		"no siren":      c.RunAction(CameraInfo{Model: "HL_BCP"}, "siren_on"),
		"no light":      c.SetProperty(CameraInfo{Model: "GW_GC2"}, "P1056", "1"),
		"unknown P-id":  c.SetProperty(CameraInfo{Model: "HL_PAN4"}, "P9999", "1"),
		"classic state": func() error { _, err := c.GetDeviceState(CameraInfo{Model: "HL_CAM4"}); return err }(),
	} {
		if !errors.Is(err, ErrNotSupported) {
			t.Errorf("%s: %v, want ErrNotSupported", name, err)
		}
	}
	if s.calls != 0 {
		t.Errorf("%d requests, want none", s.calls)
	}
}

func TestDeviceMgmtToggle(t *testing.T) {
	s, c := newDeviceMgmtServer(t, `{"status":200,"response":{}}`)
	cam := CameraInfo{MAC: "AABB", Model: "HL_PAN4"}
	for _, tt := range []struct{ pid, value, page, toggle, status string }{
		{"P1", "0", "cam_device_notify", "ge.push_switch", "0"},
		{"P1047", "1", "cam_event_recording", "ge.motion_detect_recording", "1"},
	} {
		if err := c.SetProperty(cam, tt.pid, tt.value); err != nil {
			t.Fatalf("%s: %v", tt.pid, err)
		}
		if s.method != http.MethodPut || s.path != "/sub/toggle-management" {
			t.Errorf("%s: %s %s", tt.pid, s.method, s.path)
		}
		if got := s.header.Get("signature2"); got != signMsg("9319141212m2ik", s.raw, "tok") {
			t.Errorf("%s: signature %q is not over the sent body", tt.pid, got)
		}
		want := `[{"device_firmware":"1234567890","device_id":"AABB","device_model":"HL_PAN4","page_id":["` + tt.page +
			`"],"toggle_update":[{"toggle_id":"` + tt.toggle + `","toggle_status":"` + tt.status + `"}]}]`
		if got := compactJSON(t, s.body["data"]); got != want {
			t.Errorf("%s: data %s\nwant %s", tt.pid, got, want)
		}
	}
	calls := s.calls
	if err := c.SetProperty(cam, "P1001", "1"); err != nil || s.calls != calls {
		t.Errorf("P1001: %v, %d requests, want none", err, s.calls-calls)
	}

	s.reply = `{"status":403,"response":{"errors":[{"message":"no permission"}]}}`
	if err := c.SetProperty(cam, "P1", "1"); err == nil || !strings.Contains(err.Error(), "no permission") {
		t.Errorf("status 403: %v", err)
	}
}

func TestGetDeviceSettings(t *testing.T) {
	s, c := newDeviceMgmtServer(t, `{"code":1,"data":{"capabilities":[
		{"name":"camera","properties":{"night-shot":"auto","infrared-mode":true,"rotate-angle":180,"time-watermark":false}},
		{"name":"indicator-light","properties":{"mode":"off"}},
		{"name":"motion-detection","properties":{"motion-tag":null,"sensitivity-motion":"40","motion-warning-interval":3,"motion-warning-sound":7}}]}}`)
	got, err := c.GetDeviceSettings(CameraInfo{Model: "ME_WCO3"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"irled":"on","motion_sensitivity":"40","night_vision":"auto","rotate":"on","status_light":"off","time_watermark":"off","warning_interval":"once"}`; compactJSON(t, got) != want {
		t.Errorf("settings %s, want %s", compactJSON(t, got), want)
	}
	want := `[{"name":"battery","properties":["power-saving"]},{"name":"camera","properties":["infrared-mode","logo-watermark","night-shot","night-shot-condition","rotate-angle","sound-collection-on","time-watermark","wdr"]},` +
		`{"name":"camera-pnt","properties":["scan","tracking-ai"]},{"name":"camera-position","properties":["moving-speed"]},{"name":"floodlight","properties":["ambient-brightness","ambient-enabled"]},{"name":"indicator-light","properties":["mode"]},{"name":"motion-detection","properties":["motion-tag","motion-warning-interval","motion-warning-sound","motion-warning-switch","sensitivity-motion"]},` +
		`{"name":"sound-detection","properties":["on","sensitivity"]},{"name":"spotlight","properties":["brightness","flash-at-siren","lighting-time","motion-activate-light-switch"]}]`
	if got := compactJSON(t, s.body["capabilities"]); got != want {
		t.Errorf("groups %s\nwant %s", got, want)
	}
	if _, err := c.GetDeviceSettings(CameraInfo{Model: "GW_WC"}); !errors.Is(err, ErrNotSupported) {
		t.Errorf("Window Cam: %v", err)
	}
}

func TestSetDeviceSettingForms(t *testing.T) {
	s, c := newDeviceMgmtServer(t, `{"code":1}`)
	for _, tt := range []struct{ name, value, want string }{
		{"rotate", "on", `{"name":"camera","properties":[{"prop":"rotate-angle","value":180}]}`},
		{"time_watermark", "off", `{"name":"camera","properties":[{"prop":"time-watermark","value":false}]}`},
		{"motion_sensitivity", "40", `{"name":"motion-detection","properties":[{"prop":"sensitivity-motion","value":40}]}`},
		{"bulb_color", "#ff8000", `{"name":"bulb","properties":[{"prop":"light-mode","value":"color"},{"prop":"color","value":"0xFF8000"}]}`},
		{"motion_light_time", "180", `{"name":"floodlight","properties":[{"prop":"lighting-time","value":180}]}`},
		{"warning_tone", "voice", `{"name":"motion-detection","properties":[{"prop":"motion-warning-sound","value":0}]}`},
		{"warning_interval", "60", `{"name":"motion-detection","properties":[{"prop":"motion-warning-interval","value":2}]}`},
		{"light_for", "90", `{"functions":[{"in":{"secs":90},"name":"turn-on-for"}],"name":"spotlight"}`},
		{"chime_type", "mechanical", `{"name":"chime","properties":[{"prop":"chime-type","value":"mechanical"}]}`},
		{"chime_length", "3", `{"name":"chime","properties":[{"prop":"ring-tone-length","value":3}]}`},
		{"ring_chime", "30", `{"functions":[{"in":{"ringtone":"1","volume":30},"name":"ring"}],"name":"chime"}`},
		{"quick_reply", "package", `{"functions":[{"in":{"voice_id":3},"name":"doorbell-quickreply"}],"name":"doorbell"}`},
	} {
		model := "HL_BCP"
		switch tt.name {
		case "light_for":
			model = "HL_PAN4"
		case "quick_reply", "chime_type", "chime_length":
			model = "ME_DB1"
		}
		if err := c.SetDeviceSetting(CameraInfo{Model: model}, tt.name, tt.value); err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if got := compactJSON(t, s.body["capabilities"]); got != "["+tt.want+"]" {
			t.Errorf("%s: sent %s, want [%s]", tt.name, got, tt.want)
		}
	}
	// The names are the model's own.
	for model, want := range map[string]string{
		"LD_CFP":  `{"name":"floodlight","properties":[{"prop":"ambient-light-switch","value":true}]}`,
		"ME_WCO3": `{"name":"floodlight","properties":[{"prop":"ambient-enabled","value":true}]}`,
	} {
		if err := c.SetDeviceSetting(CameraInfo{Model: model}, "ambient_light", "on"); err != nil {
			t.Errorf("%s: %v", model, err)
		}
		if got := compactJSON(t, s.body["capabilities"]); got != "["+want+"]" {
			t.Errorf("%s: sent %s, want [%s]", model, got, want)
		}
	}
	calls := s.calls
	for name, value := range map[string]string{"rotate": "90", "motion_sensitivity": "high", "bulb_color": "red", "warning_interval": "2"} {
		if err := c.SetDeviceSetting(CameraInfo{Model: "HL_BCP"}, name, value); err == nil {
			t.Errorf("%s takes %q", name, value)
		}
	}
	for _, reply := range []string{"", "tone"} {
		if err := c.SetDeviceSetting(CameraInfo{Model: "ME_DB1"}, "quick_reply", reply); err == nil {
			t.Errorf("quick_reply takes %q", reply)
		}
	}
	if s.calls != calls {
		t.Error("a bad value went to the service")
	}
	if got := (cloudSetting{form: formColor}).decode("0xFF8000"); got != "#ff8000" {
		t.Errorf("color %q", got)
	}
}

func TestModelSettings(t *testing.T) {
	warned := []string{"GW_GC1", "GW_GC2", "GW_OG2", "GW_PANOG", "GW_WBDC", "HL_BC2", "HL_BCP", "HL_CAM4B", "HL_PAN4", "LD_CFP", "ME_BTC", "ME_DB1", "ME_WCO3"}
	for name, models := range map[string][]string{
		"ambient_light":        {"LD_CFP", "ME_WCO3"},
		"ambient_brightness":   {"LD_CFP", "ME_WCO3"},
		"warning_tone":         warned,
		"warning_interval":     warned,
		"warning_sound":        slices.Concat([]string{"GW_DBD", "GW_DUO"}, warned),
		"wdr":                  {"AN_RSCW", "GW_OG2", "GW_WBDC", "HL_BC2", "ME_DB1", "ME_WCO3"},
		"night_trigger":        {"HL_BC2", "HL_BCP", "HL_CAM4B", "HL_PAN4", "ME_WCO3"},
		"speaker_volume":       {"GW_WBDC", "HL_BC2", "ME_DB1"},
		"motion_tracking":      {"HL_BCP", "HL_PAN4", "ME_WCO3"},
		"spotlight_brightness": {"AN_RSCW", "GW_OG2", "HL_BC2", "HL_BCP", "HL_CAM4B", "HL_PAN4", "LD_CFP", "ME_BTC", "ME_WCO3"},
		"siren_light":          {"GW_OG2", "HL_BC2", "HL_BCP", "HL_CAM4B", "HL_PAN4", "LD_CFP", "ME_BTC", "ME_WCO3"},
		"power_saving":         {"AN_RSCW", "GW_DBD", "ME_BTC", "ME_DB1", "ME_WCO3"},
		"chime_type":           {"ME_DB1"},
		"chime_length":         {"ME_DB1"},
		"pan_cruise":           {"HL_BCP", "HL_PAN4", "ME_WCO3"},
		"pan_speed":            {"HL_BCP", "HL_PAN4", "ME_WCO3"},
		"motion_light":         {"AN_RSCW", "GW_OG2", "HL_BCP", "HL_PAN4", "LD_CFP", "ME_BTC", "ME_WCO3"},
		"motion_light_time":    {"GW_OG2", "HL_BCP", "HL_CAM4B", "HL_PAN4", "LD_CFP", "ME_BTC", "ME_WCO3"},
		"light_for":            {"AN_RSCW", "HL_PAN4", "ME_WCO3"},
		"sound_detection":      {"HL_PAN4", "ME_WCO3"},
		"sound_sensitivity":    {"GW_OG2", "GW_WBDC", "HL_BCP", "HL_PAN4", "ME_WCO3"},
		"quick_reply":          {"ME_DB1"},
		"ring_chime":           {"GW_GC1", "GW_GC1B", "GW_GC2", "GW_OG2", "GW_PANOG", "GW_WBDC", "GW_WC", "HL_BCP", "HL_CAM4B", "HL_PAN4", "ME_BTC", "ME_DB1"},
	} {
		var got []string
		for _, model := range slices.Sorted(maps.Keys(deviceMgmtModels)) {
			if (CameraInfo{Model: model}).HasCloudSetting(name) {
				got = append(got, model)
			}
		}
		if !slices.Equal(got, models) {
			t.Errorf("%s: models %v, want %v", name, got, models)
		}
	}
}

func TestGetDeviceState(t *testing.T) {
	s, c := newDeviceMgmtServer(t, `{"code":1,"data":{"capabilities":[
		{"name":"iot-device","properties":{"iot-state":true,"iot-power":true,"push-switch":false}},
		{"name":"camera","properties":{"motion-detect-recording":1}},
		{"name":"spotlight","properties":{"on":"0"}},
		{"name":"siren","properties":{"state":null}},
		{"name":"battery","properties":{"battery-level":"87"}}]}}`)
	st, err := c.GetDeviceState(CameraInfo{MAC: "AABB", Model: "ME_WCO3"})
	if err != nil {
		t.Fatal(err)
	}
	if got := compactJSON(t, st); got != `{"Power":true,"Notifications":false,"Motion":true,"Siren":null,"Light":false,"Battery":87}` {
		t.Errorf("state = %s", got)
	}
	if s.path != "/dm/device-property/get_iot_prop" {
		t.Errorf("path = %s", s.path)
	}

	if want := `{"iid":2,"name":"battery","properties":["battery-level"]}`; compactJSON(t, s.body["capabilities"].([]any)[0]) != want {
		t.Errorf("groups %s", compactJSON(t, s.body["capabilities"]))
	}

	// A model gets only its own groups.
	groups := func(model string) string {
		if _, err := c.GetDeviceState(CameraInfo{Model: model}); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, g := range s.body["capabilities"].([]any) {
			names = append(names, g.(map[string]any)["name"].(string))
		}
		return strings.Join(names, " ")
	}
	for model, want := range map[string]string{
		"HL_BCP":  "camera floodlight iot-device",
		"GW_GC1":  "camera iot-device siren spotlight",
		"GW_GC2":  "camera iot-device siren",
		"AN_RSCW": "battery camera iot-device siren spotlight",
		"GW_DBD":  "battery iot-device",
	} {
		if got := groups(model); got != want {
			t.Errorf("%s: groups %q, want %q", model, got, want)
		}
	}
}
