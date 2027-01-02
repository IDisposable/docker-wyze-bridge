package wyzeapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestGetCameraKVSConfigWakeup(t *testing.T) {
	const wake, streams = "/dm/action/run_action", "/v4/camera/get_streams"
	for _, tt := range []struct {
		name, model, power string
		wakeStatus         int
		want               []string
	}{
		{"battery camera", "AN_RSCW", "on", http.StatusOK, []string{wake, streams}},
		{"power not known", "AN_RSCW", "", http.StatusOK, []string{wake, streams}},
		{"turned off", "AN_RSCW", "off", http.StatusOK, []string{streams}},
		{"refused wakeup", "AN_RSCW", "on", http.StatusBadRequest, []string{wake, streams}},
		{"on wires", "LD_CFP", "on", http.StatusOK, []string{streams}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				if r.URL.Path == wake {
					if b, _ := io.ReadAll(r.Body); !strings.Contains(string(b), `"wakeup"`) {
						t.Errorf("wakeup body %s", b)
					}
					w.WriteHeader(tt.wakeStatus)
					io.WriteString(w, `{"code":1,"data":{}}`)
					return
				}
				io.WriteString(w, `{"code":"1","data":[{"params":{"signaling_url":"wss://example.test/?a=b"}}]}`)
			}))
			defer srv.Close()
			c := authTestClient(srv.URL)
			c.NewWyzeURL, c.DeviceMgmtURL = srv.URL, srv.URL+"/dm"
			c.SetAuth(&AuthState{AccessToken: "tok", PhoneID: "ph", ExpiresAt: time.Now().Add(time.Hour)})

			cfg, err := c.GetCameraKVSConfig(CameraInfo{MAC: "AABB", Model: tt.model, Power: tt.power})
			if err != nil || cfg.SignalingURL != "wss://example.test/?a=b" {
				t.Fatalf("config %+v, error %v", cfg, err)
			}
			if !slices.Equal(paths, tt.want) {
				t.Errorf("requests %v, want %v", paths, tt.want)
			}
		})
	}
}
