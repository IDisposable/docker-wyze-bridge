package webui

import (
	"context"
	"errors"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
)

// setCameraProperty sends a camera setting through camcmd. It returns
// the value to publish as soon as one path applies it; the cloud send
// goes on after the reply.
func (s *Server) setCameraProperty(cam *camera.Camera, property, raw string) (string, error) {
	sender := &camcmd.Sender{Log: s.log}
	if ctl := s.ptz.Load(); ctl != nil {
		sender.Local = ctl
		sender.Wake = ctl.Woken()
		sender.Light = ctl.ControlWoken()
	}
	if s.cloud != nil {
		sender.Cloud = s.cloud
	}
	info := cam.GetInfo()
	target := camcmd.Target{Name: cam.Name(), Info: info, TUTK: cam.UsesTUTK()}
	if s.camMgr != nil {
		target.LightStream = s.camMgr.LightStream(cam.Name())
	}

	ctx := s.rootCtx
	if ctx == nil {
		ctx = context.Background()
	}
	applied := make(chan string, 1)
	failed := make(chan error, 1)
	go func() {
		err := sender.Set(ctx, target, property, raw, func(publish string) { applied <- publish })
		if err != nil {
			failed <- err
		}
	}()
	select {
	case v := <-applied:
		return v, nil
	case err := <-failed:
		return "", err
	case <-ctx.Done():
		return "", errors.New("bridge is shutting down")
	}
}
