package wyzeapi

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMoveGarageDoor(t *testing.T) {
	door := CameraInfo{Model: "WYZE_CAKP2JFUS", MAC: "AABB", Dongle: "HL_CGDC"}
	for _, tt := range []struct {
		name, state string
		open        bool
		triggers    int
		err         error
	}{
		{"open a closed door", "2", true, 1, nil},
		{"open a door that the app closed", "0", true, 1, nil},
		{"open an open door", "1", true, 0, nil},
		{"close an open door", "1", false, 1, nil},
		{"close a closed door", "2", false, 0, nil},
		{"not known", "", false, 0, ErrGarageUnknown},
	} {
		triggers := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if strings.HasSuffix(r.URL.Path, "/run_action") {
				if !strings.Contains(string(b), `"garage_door_trigger"`) {
					t.Errorf("%s: action %s", tt.name, b)
				}
				triggers++
			}
			io.WriteString(w, `{"code":"1","data":{"property_list":[{"pid":"P1056","value":"`+tt.state+`"}]}}`)
		}))
		c := authTestClient(srv.URL)
		c.WyzeURL = srv.URL
		c.SetAuth(&AuthState{AccessToken: "tok", PhoneID: "ph", ExpiresAt: time.Now().Add(time.Hour)})
		if err := c.MoveGarageDoor(door, tt.open); !errors.Is(err, tt.err) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.err)
		}
		if triggers != tt.triggers {
			t.Errorf("%s: %d triggers, want %d", tt.name, triggers, tt.triggers)
		}
		if tt.triggers > 0 {
			// The state can be old while the door moves.
			for _, open := range []bool{true, false} {
				if err := c.MoveGarageDoor(door, open); !errors.Is(err, ErrGarageMoving) || triggers != 1 {
					t.Errorf("%s: second command: %v, %d triggers", tt.name, err, triggers)
				}
			}
		}
		srv.Close()
	}

	c := &Client{}
	for _, cam := range []CameraInfo{{Model: "WYZE_CAKP2JFUS"}, {Model: "WYZE_CAKP2JFUS", Dongle: "HL_CFL"}, {Model: "HL_PAN4", Dongle: "HL_CGDC"}} {
		if err := c.MoveGarageDoor(cam, true); !errors.Is(err, ErrNotSupported) {
			t.Errorf("%s with %q: %v", cam.Model, cam.Dongle, err)
		}
	}
}
