package camera

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestStraightenOption(t *testing.T) {
	mgr, _ := newTestManager(t)
	add := func(name, model, mac string) *Camera {
		cam := NewCamera(wyzeapi.CameraInfo{Name: name, Nickname: name, Model: model, MAC: mac}, "hd", true, false)
		mgr.cameras[name] = cam
		return cam
	}
	bell, v3 := add("bell", "GW_BE1", "AABBCCDDEE01"), add("v3", "WYZE_CAKP2JFUS", "AABBCCDDEE02")
	if _, on := mgr.Straighten(v3); on {
		t.Error("on for a camera with no lens correction")
	}
	if _, on := mgr.Straighten(bell); !on {
		t.Error("off by default for the doorbell")
	}
	if err := mgr.SetOption(context.Background(), "bell", config.OptStraighten, "off"); err != nil {
		t.Fatal(err)
	}
	if k, on := mgr.Straighten(bell); on || k == [2]float64{} {
		t.Errorf("after off: %v %v", k, on)
	}
	if b := []byte("not a picture"); !bytes.Equal(mgr.StraightenJPEG(bell, b), b) {
		t.Error("the picture changes while the option is off")
	}
	if err := mgr.SetOption(context.Background(), "bell", config.OptStraighten, ""); err != nil {
		t.Fatal(err)
	}
	if b := []byte("not a picture"); !bytes.Equal(mgr.StraightenJPEG(bell, b), b) {
		t.Error("a snapshot that does not decode is lost")
	}
}

// A white line that bows out to the edges becomes straight, in each chroma
// format and shape.
func TestStraightenJPEG(t *testing.T) {
	k := [2]float64{-0.7071, 0.5}
	for _, size := range []image.Point{{480, 480}, {480, 266}, {481, 267}} {
		for _, ratio := range []image.YCbCrSubsampleRatio{image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio444} {
			img := image.NewYCbCr(image.Rectangle{Max: size}, ratio)
			for i := range img.Cb {
				img.Cb[i], img.Cr[i] = 128, 128
			}
			w, h := float64(size.X), float64(size.Y)
			// The curve that comes from the straight line at u = 0.3.
			for y := range size.Y * 4 {
				u, v := 0.3, (float64(y)/4/h-0.5)*h/w
				r2 := u*u + v*v
				f := 1 + r2*(k[0]+r2*k[1])
				cx, cy := (u*f+0.5)*w, (v*f*w/h+0.5)*h
				for dx := -3; dx <= 3; dx++ {
					img.Y[img.YOffset(int(cx)+dx, min(int(cy), size.Y-1))] = 255
				}
			}
			var in bytes.Buffer
			if err := jpeg.Encode(&in, img, &jpeg.Options{Quality: 95}); err != nil {
				t.Fatal(err)
			}
			b, err := straightenJPEG(in.Bytes(), k)
			if err != nil {
				t.Fatal(err)
			}
			out, err := jpeg.Decode(bytes.NewReader(b))
			if err != nil || out.Bounds().Size() != size {
				t.Fatalf("%v: %v %v", size, out.Bounds(), err)
			}
			for _, y := range []int{4, size.Y / 4, size.Y / 2, size.Y - 5} {
				if g := color.GrayModel.Convert(out.At(int(0.8*w), y)).(color.Gray).Y; g < 200 {
					t.Errorf("%v %v: no line at row %d (%d)", size, ratio, y, g)
				}
			}
		}
	}
	if _, err := straightenJPEG([]byte("x"), k); err == nil {
		t.Error("no error for a bad picture")
	}
}

func BenchmarkStraightenJPEG(b *testing.B) {
	var in bytes.Buffer
	if err := jpeg.Encode(&in, image.NewYCbCr(image.Rect(0, 0, 1440, 1440), image.YCbCrSubsampleRatio420), nil); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := straightenJPEG(in.Bytes(), [2]float64{-0.7071, 0.5}); err != nil {
			b.Fatal(err)
		}
	}
}
