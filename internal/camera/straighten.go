package camera

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"math"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
)

// Straighten gives the lens correction of cam's picture, and whether it is on.
// It is on until the user saves the option as off. The zero correction is for
// a camera that has none.
func (m *Manager) Straighten(cam *Camera) (k [2]float64, on bool) {
	k = cam.GetInfo().LensCurve()
	return k, k != [2]float64{} && m.SavedOptions(cam)[config.OptStraighten] != "off"
}

// StraightenJPEG corrects a snapshot of cam when the correction is on. The
// snapshot comes back as it is when that fails.
func (m *Manager) StraightenJPEG(cam *Camera, b []byte) []byte {
	k, on := m.Straighten(cam)
	if !on {
		return b
	}
	out, err := straightenJPEG(b, k)
	if err != nil {
		m.log.Warn().Err(err).Str("cam", cam.Name()).Msg("cannot straighten the snapshot")
		return b
	}
	return out
}

func straightenJPEG(b []byte, k [2]float64) ([]byte, error) {
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	src, ok := img.(*image.YCbCr)
	if !ok {
		return nil, fmt.Errorf("cannot straighten a %T", img)
	}
	r := src.Bounds()
	dst := image.NewYCbCr(r, src.SubsampleRatio)
	ratio := float64(r.Dy()) / float64(r.Dx())
	straightenPlane(dst.Y, dst.YStride, src.Y, src.YStride, r.Dx(), r.Dy(), ratio, k)
	// The chroma planes have one size, set by the subsample ratio.
	last := src.COffset(r.Max.X-1, r.Max.Y-1)
	cw, ch := last%src.CStride+1, last/src.CStride+1
	straightenPlane(dst.Cb, dst.CStride, src.Cb, src.CStride, cw, ch, ratio, k)
	straightenPlane(dst.Cr, dst.CStride, src.Cr, src.CStride, cw, ch, ratio, k)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// straightenPlane fills dst from src. A point at the distance r from the
// center comes from r * (1 + k0*r^2 + k1*r^4); distances are in picture
// widths, and ratio is the height in widths. static/video-stream.js does the
// same for the live picture.
func straightenPlane(dst []byte, dstStride int, src []byte, srcStride, w, h int, ratio float64, k [2]float64) {
	for y := range h {
		v := ((float64(y)+0.5)/float64(h) - 0.5) * ratio
		row := dst[y*dstStride : y*dstStride+w]
		for x := range row {
			u := (float64(x)+0.5)/float64(w) - 0.5
			r2 := u*u + v*v
			f := 1 + r2*(k[0]+r2*k[1])
			sx := (u*f+0.5)*float64(w) - 0.5
			sy := (v*f/ratio+0.5)*float64(h) - 0.5
			row[x] = sample(src, srcStride, w, h, sx, sy)
		}
	}
}

// sample is the bilinear value at (x, y), with the edge repeated outside.
func sample(p []byte, stride, w, h int, x, y float64) byte {
	x = min(max(x, 0), float64(w-1))
	y = min(max(y, 0), float64(h-1))
	x0, y0 := int(x), int(y)
	x1, y1 := min(x0+1, w-1), min(y0+1, h-1)
	fx, fy := x-float64(x0), y-float64(y0)
	top := float64(p[y0*stride+x0])*(1-fx) + float64(p[y0*stride+x1])*fx
	bottom := float64(p[y1*stride+x0])*(1-fx) + float64(p[y1*stride+x1])*fx
	return byte(math.Round(top*(1-fy) + bottom*fy))
}
