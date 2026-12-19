package hacore

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/rs/zerolog"
)

// fakeHA is HA Core's config flow REST API and websocket API, with
// generic camera entries.
type fakeHA struct {
	t        *testing.T
	mu       sync.Mutex
	entries  map[string]bool   // generic config entry IDs
	entities map[string]string // entity_id -> unique_id (platform generic)
	titles   map[string]string
	devices  map[string]map[string]any // device ID -> name, name_by_user, area_id
	updates  []map[string]any          // device registry updates
	inputs   []map[string]any
	aborted  int
	failUser bool
}

func newFakeHA(t *testing.T) (*fakeHA, *httptest.Server) {
	f := &fakeHA{t: t, entries: map[string]bool{}, entities: map[string]string{}, titles: map[string]string{},
		devices: map[string]map[string]any{"mqttdev": {"name": "Wyze Cam v3", "name_by_user": "Office Camera", "area_id": "marcs_office"}}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeHA) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/websocket" {
		f.ws(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer tok" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == flowPath && r.Method == http.MethodPost:
		writeJSON(w, map[string]any{"type": "form", "flow_id": "f1", "step_id": "user"})
	case r.URL.Path == flowPath+"/f1" && r.Method == http.MethodDelete:
		f.aborted++
	case r.URL.Path == flowPath+"/f1" && r.Method == http.MethodPost:
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.inputs = append(f.inputs, in)
		if _, ok := in["confirmed_ok"]; ok {
			id := "entry1"
			f.entries[id] = true
			f.entities["camera.127_0_0_1"] = id
			f.devices["dev-"+id] = map[string]any{"name": "127_0_0_1"}
			writeJSON(w, map[string]any{"type": "create_entry", "flow_id": "f1", "result": map[string]any{"entry_id": id, "domain": "generic"}})
			return
		}
		if f.failUser {
			writeJSON(w, map[string]any{"type": "form", "flow_id": "f1", "step_id": "user", "errors": map[string]string{"base": "timeout"}})
			return
		}
		writeJSON(w, map[string]any{"type": "form", "flow_id": "f1", "step_id": "user_confirm"})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeHA) ws(w http.ResponseWriter, r *http.Request) {
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		f.t.Errorf("upgrade: %v", err)
		return
	}
	defer conn.Close()
	_ = conn.WriteJSON(map[string]string{"type": "auth_required"})
	var auth map[string]any
	if conn.ReadJSON(&auth) != nil || auth["access_token"] != "tok" {
		_ = conn.WriteJSON(map[string]string{"type": "auth_invalid"})
		return
	}
	_ = conn.WriteJSON(map[string]string{"type": "auth_ok"})
	for {
		var cmd map[string]any
		if conn.ReadJSON(&cmd) != nil {
			return
		}
		f.mu.Lock()
		var result any
		switch cmd["type"] {
		case "config_entries/get":
			var list []map[string]string
			for id := range f.entries {
				list = append(list, map[string]string{"entry_id": id})
			}
			result = list
		case "config_entries/update":
			f.titles[cmd["entry_id"].(string)] = cmd["title"].(string)
		case "config/entity_registry/list":
			list := []map[string]string{{"entity_id": "camera.basement", "platform": "mqtt", "unique_id": "wyze_AABBCCDDEEFF", "device_id": "mqttdev"}}
			for eid, uid := range f.entities {
				list = append(list, map[string]string{"entity_id": eid, "platform": "generic", "unique_id": uid, "device_id": "dev-" + uid})
			}
			result = list
		case "config/device_registry/list":
			var list []map[string]any
			for id, d := range f.devices {
				row := map[string]any{"id": id}
				maps.Copy(row, d)
				list = append(list, row)
			}
			result = list
		case "config/device_registry/update":
			f.updates = append(f.updates, cmd)
			d := f.devices[cmd["device_id"].(string)]
			for _, k := range []string{"name_by_user", "area_id"} {
				if v, ok := cmd[k]; ok {
					d[k] = v
				}
			}
		case "config/entity_registry/update":
			if _, ok := cmd["name"]; ok {
				f.t.Errorf("entity name set: %v; the entity must show the device name", cmd["name"])
			}
			old := cmd["entity_id"].(string)
			uid := f.entities[old]
			delete(f.entities, old)
			f.entities[cmd["new_entity_id"].(string)] = uid
		}
		f.mu.Unlock()
		_ = conn.WriteJSON(map[string]any{"id": cmd["id"], "type": "result", "success": true, "result": result})
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func testManager(t *testing.T, srv *httptest.Server, entries map[string]string) (*StreamCameras, *map[string]string) {
	saved := new(map[string]string)
	base, _ := url.Parse("rtsp://user:pa%40ss@127.0.0.1:8554/")
	m := NewStreamCameras(&Client{BaseURL: srv.URL, Token: "tok"}, base, entries, func(e map[string]string) { *saved = e }, zerolog.Nop())
	return m, saved
}

var basement = Camera{MAC: "AABBCCDDEEFF", Name: "basement_camera", Nickname: "Basement Camera", EntityID: "camera.wyze_aabbccddeeff_live", Source: "wyze_AABBCCDDEEFF"}

func TestEnsureCreatesAndNames(t *testing.T) {
	f, srv := newFakeHA(t)
	m, saved := testManager(t, srv, nil)

	m.Ensure(context.Background(), basement)

	if got := m.EntryID("AABBCCDDEEFF"); got != "entry1" {
		t.Fatalf("EntryID = %q, want entry1", got)
	}
	if (*saved)["AABBCCDDEEFF"] != "entry1" {
		t.Errorf("saved = %v", *saved)
	}
	if len(f.inputs) != 2 {
		t.Fatalf("flow inputs = %v", f.inputs)
	}
	user := f.inputs[0]
	if user["stream_source"] != "rtsp://user:pa%40ss@127.0.0.1:8554/basement_camera" {
		t.Errorf("stream_source = %v", user["stream_source"])
	}
	if _, ok := user["still_image_url"]; ok {
		t.Error("still_image_url sent; HA should take stills from the stream")
	}
	if adv, _ := user["advanced"].(map[string]any); adv["framerate"] == nil {
		t.Errorf("advanced section = %v", user["advanced"])
	}
	if f.titles["entry1"] != "Office Camera (generic)" {
		t.Errorf("title = %q", f.titles["entry1"])
	}
	if f.entities["camera.wyze_aabbccddeeff_live"] != "entry1" {
		t.Errorf("entities = %v", f.entities)
	}
	if d := f.devices["dev-entry1"]; d["name_by_user"] != "Office Camera (generic)" || d["area_id"] != "marcs_office" {
		t.Errorf("device = %v, want the MQTT device's name and area", d)
	}
}

func TestEnsureNamesFromNicknameWithoutMQTTCamera(t *testing.T) {
	f, srv := newFakeHA(t)
	m, _ := testManager(t, srv, nil)
	cam := basement
	cam.Source = ""

	m.Ensure(context.Background(), cam)

	if f.titles["entry1"] != "Basement Camera (generic)" {
		t.Errorf("title = %q", f.titles["entry1"])
	}
	if d := f.devices["dev-entry1"]; d["name_by_user"] != "Basement Camera (generic)" || d["area_id"] != nil {
		t.Errorf("device = %v, want the nickname and no area", d)
	}
}

func TestEnsureSkipsWhenEntryExists(t *testing.T) {
	f, srv := newFakeHA(t)
	f.entries["entry9"] = true
	m, _ := testManager(t, srv, map[string]string{"AABBCCDDEEFF": "entry9"})

	m.Ensure(context.Background(), basement)

	if len(f.inputs) != 0 {
		t.Errorf("flow ran for a camera that has an entry: %v", f.inputs)
	}
}

func TestEnsureLabelsExistingDeviceOnce(t *testing.T) {
	f, srv := newFakeHA(t)
	f.entries["entry9"] = true
	f.entities["camera.127_0_0_1"] = "entry9"
	f.devices["dev-entry9"] = map[string]any{"name": "127_0_0_1"}
	m, _ := testManager(t, srv, map[string]string{"AABBCCDDEEFF": "entry9"})

	m.Ensure(context.Background(), basement)
	m.Ensure(context.Background(), basement)

	if d := f.devices["dev-entry9"]; d["name_by_user"] != "Office Camera (generic)" || d["area_id"] != "marcs_office" {
		t.Errorf("device = %v", d)
	}
	if len(f.updates) != 1 {
		t.Errorf("device updates = %d, want 1", len(f.updates))
	}
}

func TestEnsureKeepsUserDeviceNameAndArea(t *testing.T) {
	f, srv := newFakeHA(t)
	f.entries["entry9"] = true
	f.entities["camera.127_0_0_1"] = "entry9"
	f.devices["dev-entry9"] = map[string]any{"name": "127_0_0_1", "name_by_user": "Mine", "area_id": "porch"}
	m, _ := testManager(t, srv, map[string]string{"AABBCCDDEEFF": "entry9"})

	m.Ensure(context.Background(), basement)

	if len(f.updates) != 0 {
		t.Errorf("device updated over the user's values: %v", f.updates)
	}
}

func TestEnsureRemakesDeletedEntry(t *testing.T) {
	f, srv := newFakeHA(t)
	m, _ := testManager(t, srv, map[string]string{"AABBCCDDEEFF": "gone"})

	m.Ensure(context.Background(), basement)

	if m.EntryID("AABBCCDDEEFF") != "entry1" || len(f.inputs) != 2 {
		t.Errorf("entry = %q, inputs = %v", m.EntryID("AABBCCDDEEFF"), f.inputs)
	}
}

func TestEnsureFailureAbortsAndWaits(t *testing.T) {
	f, srv := newFakeHA(t)
	f.failUser = true
	m, _ := testManager(t, srv, nil)

	m.Ensure(context.Background(), basement)
	m.Ensure(context.Background(), basement)

	if f.aborted != 1 {
		t.Errorf("aborted = %d, want 1", f.aborted)
	}
	if len(f.inputs) != 1 {
		t.Errorf("second Ensure ran the flow again inside the retry wait: %v", f.inputs)
	}
	if m.EntryID("AABBCCDDEEFF") != "" {
		t.Error("entry saved after a failed flow")
	}
}

func TestFlowResultEntryID(t *testing.T) {
	for raw, want := range map[string]string{
		`{"entry_id":"abc"}`: "abc",
		`"abc"`:              "abc",
		`null`:               "",
	} {
		if got := (FlowResult{Result: json.RawMessage(raw)}).EntryID(); got != want {
			t.Errorf("EntryID(%s) = %q, want %q", raw, got, want)
		}
	}
}
