package webui

import (
	"bytes"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
)

func lensServer(t *testing.T) *Server {
	t.Helper()
	srv, _ := testServer(t)
	srv.cfg.SplitLenses = true
	injectCam(srv, "yard", "GW_DUO")
	injectCam(srv, "alley", "HL_CAM4")
	return srv
}

func get(h http.HandlerFunc, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("GET", target, nil))
	return w
}

func TestTilesOfLenses(t *testing.T) {
	srv := lensServer(t)
	keys := func(order ...string) []string {
		var out []string
		for _, tl := range srv.tiles(order) {
			out = append(out, tl.key)
		}
		return out
	}
	for _, tc := range []struct{ order, want []string }{
		{nil, []string{"alley", "yard_lens1", "yard_lens2"}},
		{[]string{"yard", "alley"}, []string{"yard_lens1", "yard_lens2", "alley"}},
		{[]string{"yard_lens2", "alley", "yard_lens1"}, []string{"yard_lens2", "alley", "yard_lens1"}},
	} {
		if got := keys(tc.order...); !slices.Equal(got, tc.want) {
			t.Errorf("order %v: %v, want %v", tc.order, got, tc.want)
		}
	}
	srv.cfg.SplitLenses = false
	if got, want := keys("yard_lens2", "alley", "yard_lens1"), []string{"yard", "alley"}; !slices.Equal(got, want) {
		t.Errorf("one picture with the order of the lenses: %v, want %v", got, want)
	}
}

func TestLensPages(t *testing.T) {
	srv := lensServer(t)
	for _, tc := range []struct {
		name, target string
		h            http.HandlerFunc
		want, not    []string
	}{
		{"index", "/", srv.handleIndex, []string{`data-tile="yard_lens1"`, `data-tile="yard_lens2"`, `data-tile="alley"`}, []string{`data-tile="yard"`}},
		{"camera", "/camera/yard", srv.handleCameraPage, []string{"yard_lens1", "yard_lens2", "Lens 2"}, nil},
		{"other camera", "/camera/alley", srv.handleCameraPage, nil, []string{"_lens", "Lens 1"}},
		{"streams", "/streams.m3u8", srv.handleStreamsM3U8, []string{":8554/yard\n", ":8554/yard_lens1\n", ":8554/yard_lens2\n"}, []string{"alley_lens"}},
		{"stream", "/stream/yard_lens2.m3u8", srv.handleStreamM3U8, []string{":8554/yard_lens2\n"}, nil},
		{"api", "/api/cameras", srv.handleAPICameras, []string{`"stream":"yard_lens2"`}, []string{"alley_lens"}},
		{"dashboard", "/dashboard.yaml", srv.handleDashboardYAML, []string{"lens 1", "lens 2"}, nil},
	} {
		body := strings.ReplaceAll(get(tc.h, tc.target).Body.String(), `": "`, `":"`)
		for _, s := range tc.want {
			if !strings.Contains(body, s) {
				t.Errorf("%s: no %q in\n%s", tc.name, s, body)
			}
		}
		for _, s := range tc.not {
			if strings.Contains(body, s) {
				t.Errorf("%s: has %q", tc.name, s)
			}
		}
	}
	if w := get(srv.handleStreamM3U8, "/stream/alley_lens1.m3u8"); w.Code != http.StatusNotFound {
		t.Errorf("lens of a camera with one lens: %d", w.Code)
	}
	for src, want := range map[string]string{"yard_lens1": "yard", "yard_lens3": "", "alley_lens1": ""} {
		if got := srv.streamCamera(src); got != want {
			t.Errorf("streamCamera(%s) = %q, want %q", src, got, want)
		}
	}
}

func TestLensSnapshot(t *testing.T) {
	srv := lensServer(t)
	var pic bytes.Buffer
	if err := jpeg.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 32, 64)), nil); err != nil {
		t.Fatal(err)
	}
	var srcs []string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srcs = append(srcs, r.URL.Query().Get("src"))
		w.Write(pic.Bytes())
	}))
	t.Cleanup(fake.Close)
	srv.SetGo2RTCAPI(go2rtcmgr.NewAPIClient(fake.URL, zerolog.Nop()))

	w := get(srv.handleSnapshot, "/api/snapshot/yard_lens2")
	conf, err := jpeg.DecodeConfig(w.Body)
	if w.Code != http.StatusOK || err != nil || conf.Height != 32 {
		t.Errorf("code %d, height %d, %v", w.Code, conf.Height, err)
	}
	if slices.ContainsFunc(srcs, func(s string) bool { return s != "yard" }) {
		t.Errorf("frames of %v, want only yard", srcs)
	}
}
