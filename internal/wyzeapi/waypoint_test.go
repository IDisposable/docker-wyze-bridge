package wyzeapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestParseWaypoints(t *testing.T) {
	var list []any
	if err := json.Unmarshal([]byte(`[
		{"index":3,"horizontal":30,"vertical":31,"is_home":true},
		{"index":"1","coordinate_point":"1000, 600"},
		{"index":2,"coordinate_point":{"x":20,"y":21.7},"is_home":null},
		{"index":4,"coordinate_point":{"horizontal":"40","vertical":"41"}},
		{"index":5,"coordinate_point":"nowhere"},
		{"index":6,"horizontal":60},
		{"index":7,"horizontal":"NaN","vertical":1},
		"junk"]`), &list); err != nil {
		t.Fatal(err)
	}
	want := []Waypoint{{1000, 600, false}, {20, 21, false}, {30, 31, true}, {40, 41, false}}
	if got := parseWaypoints(list); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	src := WaypointSource(func(CameraInfo) ([]Waypoint, error) { return want, nil })
	if n, p, err := src.Home(CameraInfo{}); n != 3 || p != want[2] || err != nil {
		t.Errorf("home %d %v %v", n, p, err)
	}
	none := WaypointSource(func(CameraInfo) ([]Waypoint, error) { return want[:2], nil })
	if n, _, err := none.Home(CameraInfo{}); n != 0 || err != nil {
		t.Errorf("no home: %d %v", n, err)
	}
	if _, _, err := WaypointSource(nil).Home(CameraInfo{}); err == nil {
		t.Error("no source gave no error")
	}
}

func TestGetWaypoints(t *testing.T) {
	const ok = `{"code":"1","data":{"waypoint_list":[{"index":1,"horizontal":5,"vertical":6}]}}`
	for _, tt := range []struct {
		name, app, signed string
		calls             int
		fails             bool
	}{
		{"app request", ok, "", 1, false},
		{"signed request", `{"code":"1003","msg":"no"}`, ok, 2, false},
		{"both refused", `{"code":"1003","msg":"no"}`, `{"code":"1003","msg":"no"}`, 2, true},
	} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if r.URL.Path != "/app/v2/waypoint/get_list" || body["device_mac"] != "AABB" || body["device_model"] != "HL_PAN4" {
				t.Errorf("%s: %s %v", tt.name, r.URL.Path, body)
			}
			if r.Header.Get("signature2") != "" {
				io.WriteString(w, tt.signed)
				return
			}
			io.WriteString(w, tt.app)
		}))
		c := authTestClient(srv.URL)
		c.NewWyzeURL = srv.URL + "/app"
		c.SetAuth(&AuthState{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)})
		got, err := c.GetWaypoints(CameraInfo{MAC: "AABB", Model: "HL_PAN4"})
		srv.Close()
		if (err != nil) != tt.fails || calls != tt.calls {
			t.Errorf("%s: err %v after %d calls", tt.name, err, calls)
		}
		if !tt.fails && !slices.Equal(got, []Waypoint{{5, 6, false}}) {
			t.Errorf("%s: %v", tt.name, got)
		}
	}
}
