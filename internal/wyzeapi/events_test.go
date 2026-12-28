package wyzeapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestGetEventsByID(t *testing.T) {
	var sizes []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			IDs []string `json:"event_id_list"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.URL.Path != "/v4/device/get-event-list-by-ids" {
			t.Errorf("%s: %v", r.URL.Path, err)
		}
		sizes = append(sizes, len(body.IDs))
		events := []any{}
		for _, id := range body.IDs {
			events = append(events, map[string]any{"event_id": id})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "1", "data": map[string]any{"event_list": events}})
	}))
	defer srv.Close()
	c := NewClient(Credentials{Email: "e", Password: "p", APIID: "i", APIKey: "k"}, "test", zerolog.Nop())
	c.CloudURL = srv.URL
	c.SetAuth(&AuthState{AccessToken: "token", ExpiresAt: time.Now().Add(time.Hour)})

	ids := make([]string, maxEventIDs+1)
	for i := range ids {
		ids[i] = strconv.Itoa(i)
	}
	events, err := c.GetEventsByID(ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 2 || sizes[0] != maxEventIDs || sizes[1] != 1 {
		t.Errorf("request sizes %v", sizes)
	}
	if len(events) != len(ids) || events[maxEventIDs]["event_id"] != ids[maxEventIDs] {
		t.Errorf("%d events for %d IDs", len(events), len(ids))
	}
}
