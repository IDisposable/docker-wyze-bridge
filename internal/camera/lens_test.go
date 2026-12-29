package camera

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"slices"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func newDuo(mgr *Manager) *Camera {
	cam := NewCamera(wyzeapi.CameraInfo{Name: "yard", Nickname: "Yard", Model: "GW_DUO", MAC: "AABBCCDDEEFF", LanIP: "10.0.0.2"}, "hd", true, false)
	mgr.cameras["yard"] = cam
	return cam
}

func TestLensStreams(t *testing.T) {
	rec, client := newStreamRecorder(t)
	mgr, _ := newTestManager(t)
	mgr.cfg.SplitLenses = true
	cam := newDuo(mgr)

	mgr.registerStream(context.Background(), client, cam)
	rec.mu.Lock()
	for stream, want := range map[string]string{
		"yard_lens1": "ffmpeg:yard#video=h264/lens1of2#audio=copy",
		"yard_lens2": "ffmpeg:yard#video=h264/lens2of2#audio=copy",
	} {
		if got := rec.put[stream]; got != want {
			t.Errorf("%s src = %q, want %q", stream, got, want)
		}
	}
	rec.mu.Unlock()

	if c, l, ok := mgr.LensStream("yard_lens2"); !ok || c != cam || l.Number != 2 || l.Nickname != "Yard lens 2" {
		t.Errorf("LensStream = %v %+v %v", c, l, ok)
	}
	for _, name := range []string{"yard", "yard_lens3", "yard_lens", "porch_lens1"} {
		if _, _, ok := mgr.LensStream(name); ok {
			t.Errorf("%s is the stream of a lens", name)
		}
	}

	// After the fallback to WebRTC the picture has no stacked lenses.
	cam.SetForceWebRTC(true)
	mgr.registerStream(context.Background(), client, cam)
	if l := mgr.Lenses(cam); l != nil {
		t.Errorf("lenses over WebRTC: %v", l)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, stream := range []string{"yard_lens1", "yard_lens2"} {
		if !slices.Contains(rec.deleted, stream) {
			t.Errorf("%s stays after the fallback: deleted %v", stream, rec.deleted)
		}
	}
}

func TestLensStreamsRemovedWithTheCamera(t *testing.T) {
	rec, client := newStreamRecorder(t)
	mgr, _ := newTestManager(t)
	mgr.cfg.SplitLenses = true
	cam := newDuo(mgr)
	mgr.registerStream(context.Background(), client, cam)
	mgr.stopStreams(context.Background(), client, cam, true)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, stream := range []string{"yard", "yard_lens1", "yard_lens2"} {
		if !slices.Contains(rec.deleted, stream) {
			t.Errorf("%s stays: deleted %v", stream, rec.deleted)
		}
	}
}

func TestLensesOff(t *testing.T) {
	mgr, _ := newTestManager(t)
	cam := newDuo(mgr)
	if l := mgr.Lenses(cam); l != nil {
		t.Errorf("SPLIT_LENSES off: %v", l)
	}
	mgr.cfg.SplitLenses = true
	if l := mgr.Lenses(cam); len(l) != 2 {
		t.Errorf("SPLIT_LENSES on: %v", l)
	}
	off := false
	mgr.cfg.CamOverrides["YARD"] = config.CamOverride{SplitLenses: &off}
	if l := mgr.Lenses(cam); l != nil {
		t.Errorf("SPLIT_LENSES_YARD off: %v", l)
	}
	og := NewCamera(wyzeapi.CameraInfo{Name: "og", Model: "GW_GC1", MAC: "AABBCCDDEE00", LanIP: "10.0.0.3"}, "hd", true, false)
	if l := mgr.Lenses(og); l != nil {
		t.Errorf("a camera with one lens: %v", l)
	}
}

func TestLensCrop(t *testing.T) {
	testLensCrop(t, [2]int{1, 1}, 32, 32)
	testLensCrop(t, [2]int{1200, 1080}, 40, 36)
}

func testLensCrop(t *testing.T, heights [2]int, top, bottom int) {
	img := image.NewRGBA(image.Rect(0, 0, 32, top+bottom))
	for y := range top + bottom {
		for x := range 32 {
			c := color.RGBA{R: 255, A: 255}
			if y >= top {
				c = color.RGBA{B: 255, A: 255}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 2; n++ {
		b, err := (Lens{Number: n, Heights: heights}).Crop(buf.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		part, err := jpeg.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		if s := part.Bounds().Size(); s != image.Pt(32, []int{top, bottom}[n-1]) {
			t.Errorf("lens %d: size %v", n, s)
		}
		r, _, bl, _ := part.At(16, 16).RGBA()
		if top := r > bl; top != (n == 1) {
			t.Errorf("lens %d: red %d, blue %d", n, r, bl)
		}
	}
	if _, err := (Lens{Number: 1, Heights: heights}).Crop([]byte("not a jpeg")); err == nil {
		t.Error("Crop took data that is not a JPEG")
	}
}
