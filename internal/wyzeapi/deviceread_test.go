package wyzeapi

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// refusingServer answers a property read with the value 1 for each
// property, and refuses a request that has a property in bad. all refuses
// each request.
type refusingServer struct {
	bad   []string
	all   bool
	calls int
	asked []string // of the last request
}

func newRefusingServer(t *testing.T, bad ...string) (*refusingServer, *Client) {
	t.Helper()
	s := &refusingServer{bad: bad}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Capabilities []struct {
				Name       string   `json:"name"`
				Properties []string `json:"properties"`
			} `json:"capabilities"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		s.calls++
		s.asked = nil
		var reply []map[string]any
		refused := s.all
		for _, g := range body.Capabilities {
			values := map[string]any{}
			for _, p := range g.Properties {
				s.asked = append(s.asked, g.Name+"::"+p)
				refused = refused || slices.Contains(s.bad, g.Name+"::"+p)
				values[p] = 1
			}
			reply = append(reply, map[string]any{"name": g.Name, "properties": values})
		}
		if refused {
			io.WriteString(w, `{"code":3000,"msg":"no such property"}`)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"code": 1, "data": map[string]any{"capabilities": reply}})
	}))
	t.Cleanup(srv.Close)
	c := authTestClient(srv.URL)
	c.DeviceMgmtURL = srv.URL
	c.SetAuth(&AuthState{AccessToken: "tok", PhoneID: "ph", ExpiresAt: time.Now().Add(time.Hour)})
	return s, c
}

func TestReadPropsLeavesOutARefusedProperty(t *testing.T) {
	props := []deviceProp{{"camera", "wdr"}, {"battery", "level"}, {"camera", "volume"}, {"siren", "state"}, {"camera", "zoom"}}
	s, c := newRefusingServer(t, "camera::wdr")
	cam := CameraInfo{MAC: "AABB", Model: "ME_WCO3"}
	want := map[deviceProp]any{
		{"battery", "level"}: 1.0, {"camera", "volume"}: 1.0, {"siren", "state"}: 1.0, {"camera", "zoom"}: 1.0,
	}
	for try, calls := range []int{0, 1} { // the second read asks once
		s.calls = 0
		got, err := c.readProps(cam, props, nil)
		if err != nil || !maps.Equal(got, want) {
			t.Fatalf("try %d: %v, %v; want %v", try, got, err, want)
		}
		if calls != 0 && s.calls != calls {
			t.Errorf("try %d: %d requests, want %d", try, s.calls, calls)
		}
	}
	if want := []string{"battery::level", "camera::volume", "camera::zoom", "siren::state"}; !slices.Equal(s.asked, want) {
		t.Errorf("asked %v, want %v", s.asked, want)
	}
	// Another camera has its own list.
	if _, err := c.readProps(CameraInfo{MAC: "CCDD"}, props, nil); err != nil || s.calls < 3 {
		t.Errorf("other camera: %v after %d requests", err, s.calls)
	}
}

func TestReadPropsWhenAllIsRefused(t *testing.T) {
	var props []deviceProp
	for _, p := range "abcdefghijklmnopqrstuvwxyz" {
		props = append(props, deviceProp{"camera", string(p)})
	}
	s, c := newRefusingServer(t)
	s.all = true
	cam := CameraInfo{MAC: "AABB"}
	if _, err := c.readProps(cam, props, nil); err == nil || s.calls != readSplitMax {
		t.Errorf("err %v after %d requests, want an error after %d", err, s.calls, readSplitMax)
	}
	s.calls = 0
	if _, err := c.readProps(cam, props, nil); err == nil || s.calls != 1 {
		t.Errorf("err %v after %d requests, want an error after 1", err, s.calls)
	}
	s.all = false
	if got, err := c.readProps(cam, props, nil); err != nil || len(got) != len(props) {
		t.Errorf("%d of %d properties, %v: a refusal of all must not mark one", len(got), len(props), err)
	}
}

func TestGetHardwareStatePower(t *testing.T) {
	s, c := newDeviceMgmtServer(t, `{"code":1,"data":{"capabilities":[{"name":"battery","properties":{"charging-status":true,"power-source":2}}]}}`)
	hw, err := c.GetHardwareState(CameraInfo{MAC: "AABB", Model: "AN_RSCW"})
	if err != nil {
		t.Fatal(err)
	}
	if hw.Charging == nil || !*hw.Charging || hw.PowerSource == nil || *hw.PowerSource != 2 {
		t.Errorf("hardware = %+v", hw)
	}
	if want := `[{"name":"battery","properties":["charging-status","power-source"]},{"name":"memory-card-management","properties":["storage-status","storage-total-space","storage-used-space"]}]`; compactJSON(t, s.body["capabilities"]) != want {
		t.Errorf("groups %s", compactJSON(t, s.body["capabilities"]))
	}
	if (CameraInfo{Model: "WVOD1"}).HasHardwareState() {
		t.Error("an Outdoor Cam has a hardware state")
	}
}

func TestGetHardwareStateCard(t *testing.T) {
	for _, tt := range []struct {
		model, reply, card string
		percent            int // -1 is none
		asked              int
	}{
		{"GW_GC2", `{"name":"memory-card-management","properties":{"storage-status":"available","storage-total-space":30000,"storage-used-space":"10000"}}`, "ready", 33, 3},
		{"GW_GC2", `{"name":"memory-card-management","properties":{"storage-status":"noexisten","storage-total-space":0,"storage-used-space":0}}`, "none", -1, 3},
		{"GW_GC2", `{"name":"memory-card-management","properties":{"storage-status":"new word"}}`, "", -1, 3},
		{"GW_GC1", `{"name":"memory-card-management","properties":{"storage-status":"available"}}`, "ready", -1, 1},
		{"WYZE_CAKP2JFUS", `{"name":"memory-card-management","properties":{"storage-status":"available"}}`, "ready", -1, 1},
		{"HL_PAN4", `{"name":"sd-card","properties":{"sd-card-status":3}}`, "error", -1, 1},
		{"ME_WCO3", `{"name":"sd-card","properties":{"sd-card-status":4}}`, "formatting", -1, 6},
	} {
		s, c := newDeviceMgmtServer(t, `{"code":1,"data":{"capabilities":[`+tt.reply+`]}}`)
		hw, err := c.GetHardwareState(CameraInfo{Model: tt.model})
		if err != nil {
			t.Fatal(err)
		}
		percent := -1
		if p := hw.CardUsedPercent(); p != nil {
			percent = *p
		}
		if hw.Card != tt.card || percent != tt.percent {
			t.Errorf("%s %s: card %q, %d%%; want %q, %d%%", tt.model, tt.reply, hw.Card, percent, tt.card, tt.percent)
		}
		asked := 0
		for _, g := range s.body["capabilities"].([]any) {
			asked += len(g.(map[string]any)["properties"].([]any))
		}
		if asked != tt.asked {
			t.Errorf("%s: asked for %d properties, want %d", tt.model, asked, tt.asked)
		}
	}
}
