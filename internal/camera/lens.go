package camera

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"strings"

	"github.com/IDisposable/docker-wyze-bridge/internal/go2rtcmgr"
)

// Lens is one lens of a camera that sends the pictures of its lenses in one
// picture. The bridge serves it as a camera of its own, with the settings
// and the state of the real camera.
type Lens struct {
	Number   int    // 1 is the top picture, as in the Wyze app
	Stream   string // go2rtc stream name, <cam>_lens<Number>
	Suffix   string // follows the nickname: " lens <Number>"
	Nickname string
	// Heights is the ratio of the heights of the top and the bottom picture.
	Heights [2]int
}

// Lenses lists the lenses of cam that have a stream of their own, or none.
// Only the Gwell stream has the pictures one above the other: after a
// fallback to WebRTC the camera is one picture again.
func (m *Manager) Lenses(cam *Camera) []Lens {
	info := cam.GetInfo()
	if info.StackedLenses() != go2rtcmgr.StackedLenses || !m.cfg.CamSplitLenses(cam.Name()) {
		return nil
	}
	if _, protocol := m.streamSourceFor(cam); protocol != "gwell" {
		return nil
	}
	lenses := make([]Lens, go2rtcmgr.StackedLenses)
	for i := range lenses {
		suffix := fmt.Sprintf(" lens %d", i+1)
		lenses[i] = Lens{
			Number:   i + 1,
			Stream:   fmt.Sprintf("%s%s%d", cam.Name(), go2rtcmgr.LensSuffix, i+1),
			Suffix:   suffix,
			Nickname: info.Nickname + suffix,
			Heights:  info.LensHeights(),
		}
	}
	return lenses
}

// LensStream finds the camera and the lens of a <cam>_lens<N> stream.
func (m *Manager) LensStream(stream string) (*Camera, Lens, bool) {
	i := strings.LastIndex(stream, go2rtcmgr.LensSuffix)
	if i < 0 {
		return nil, Lens{}, false
	}
	cam := m.GetCamera(stream[:i])
	if cam == nil {
		return nil, Lens{}, false
	}
	for _, l := range m.Lenses(cam) {
		if l.Stream == stream {
			return cam, l, true
		}
	}
	return nil, Lens{}, false
}

// applyLensesLocked adds the lens streams of cam, or removes the ones left
// from a protocol that had them. Call with cam.streams.mu held.
func (m *Manager) applyLensesLocked(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	lenses := m.Lenses(cam)
	if len(lenses) == 0 {
		m.deleteLensesLocked(ctx, go2rtc, cam)
		return
	}
	cam.streams.lenses = nil
	for _, l := range lenses {
		if err := go2rtc.AddStream(ctx, l.Stream, go2rtcmgr.LensSource(cam.Name(), l.Number, l.Heights)); err != nil {
			m.log.Warn().Err(err).Str("cam", cam.Name()).Str("stream", l.Stream).Msg("failed to add lens stream to go2rtc")
		}
		// Also after an error: go2rtc can have the stream from an earlier add.
		cam.streams.lenses = append(cam.streams.lenses, l.Stream)
	}
}

func (m *Manager) deleteLensesLocked(ctx context.Context, go2rtc *go2rtcmgr.APIClient, cam *Camera) {
	var left []string
	for _, stream := range cam.streams.lenses {
		if !m.deleteStream(ctx, go2rtc, cam.Name(), stream) {
			left = append(left, stream)
		}
	}
	cam.streams.lenses = left
}

// Crop cuts the picture of the lens out of a JPEG of the camera's picture.
func (l Lens) Crop(b []byte) ([]byte, error) {
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	sub, ok := img.(interface {
		SubImage(r image.Rectangle) image.Image
	})
	if !ok {
		return nil, fmt.Errorf("cannot crop a %T", img)
	}
	r := img.Bounds()
	from, to := go2rtcmgr.LensRows(l.Number, l.Heights, r.Dy())
	r.Min.Y, r.Max.Y = r.Min.Y+from, r.Min.Y+to
	var out bytes.Buffer
	if err := jpeg.Encode(&out, sub.SubImage(r), &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
