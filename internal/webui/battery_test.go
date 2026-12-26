package webui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/config"
)

// The dashboard does not wake a battery camera: no player, and only a
// picture that the bridge already has.
func TestDashboardLeavesABatteryCameraAsleep(t *testing.T) {
	srv, calls := ptzServer(t, false)
	injectCam(srv, "bell", "GW_DBD")

	body := get(srv.handleIndex, "/").Body.String()
	if i := strings.Index(body, "<video-rtc"); i < 0 || !strings.Contains(body[:i], `<template class="player">`) {
		t.Error("the tile has a player that starts by itself")
	}
	if !strings.Contains(body, `class="play-btn"`) || !strings.Contains(body, `/api/snapshot/bell?cached=1"`) {
		t.Error("the tile has no Play button or no kept picture")
	}
	if w := get(srv.handleSnapshot, "/api/snapshot/bell?cached=1"); w.Code == http.StatusOK || len(*calls) != 0 {
		t.Errorf("no kept picture: %d, calls %v", w.Code, *calls)
	}
	srv.KeepSnapshot("bell", []byte("jpeg"))
	if w := get(srv.handleSnapshot, "/api/snapshot/bell?cached=1"); w.Body.String() != "jpeg" || len(*calls) != 0 {
		t.Errorf("kept picture: %d %q, calls %v", w.Code, w.Body, *calls)
	}

	injectCam(srv, "v4", "HL_CAM4")
	if body := get(srv.handleIndex, "/").Body.String(); strings.Count(body, `class="play-btn"`) != 1 {
		t.Error("a mains camera has a Play button")
	}
}

// AUTO_WAKE_<CAM> plays a doorbell that is on wires by itself.
func TestDashboardPlaysAWiredBatteryModel(t *testing.T) {
	srv, _ := ptzServer(t, false)
	on := true
	srv.cfg.CamOverrides = map[string]config.CamOverride{"FRONT_DOOR": {AutoWake: &on}}
	injectCam(srv, "front_door", "GW_BE1")

	body := get(srv.handleIndex, "/").Body.String()
	if !strings.Contains(body, "<video-rtc") || strings.Contains(body, `<template class="player">`) {
		t.Error("the tile has no player that starts by itself")
	}
	if strings.Contains(body, `class="play-btn"`) || strings.Contains(body, "data-manual") || strings.Contains(body, "cached=1") {
		t.Error("the tile waits for Play")
	}
}
