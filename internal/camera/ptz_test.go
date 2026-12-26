package camera

import (
	"testing"

	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzectl"
)

func TestPTZInvert(t *testing.T) {
	for _, tc := range []struct {
		model, setting string
		want           wyzectl.Invert
	}{
		{"HL_PAN3", "", wyzectl.InvertUnflipped},
		{"HL_PAN3", config.PTZInvertFollow, wyzectl.InvertUnflipped},
		{"HL_PAN3", config.PTZInvertNo, wyzectl.InvertNever},
		{"HL_PAN2", "", wyzectl.InvertNever},
		{"HL_PAN2", config.PTZInvertYes, wyzectl.InvertAlways},
		{"HL_PAN2", config.PTZInvertFollow, wyzectl.InvertFlipped},
	} {
		cfg := &config.Config{CamOverrides: map[string]config.CamOverride{"HALL": {PTZInvert: tc.setting}}}
		m := NewManager(cfg, nil, nil, zerolog.Nop())
		m.InjectCamera("hall", NewCamera(wyzeapi.CameraInfo{Name: "hall", Model: tc.model}, "hd", true, false))
		if got := m.PTZInvert("hall"); got != tc.want {
			t.Errorf("%s %q: got %d, want %d", tc.model, tc.setting, got, tc.want)
		}
	}
}
