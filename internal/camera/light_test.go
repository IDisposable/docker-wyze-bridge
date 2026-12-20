package camera

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func TestRegisterStreamAddsLightStream(t *testing.T) {
	rec, client := newStreamRecorder(t)
	mgr, _ := newTestManager(t)

	bulb := NewCamera(wyzeapi.CameraInfo{Name: "porch", Model: "HL_BC", MAC: "80482CAE6401", LanIP: "192.0.2.10", P2PID: "UID1", ENR: "enr"}, "hd", true, false)
	flood := NewCamera(wyzeapi.CameraInfo{Name: "yard", Model: "HL_CFL2", MAC: "80482CAE6402", LanIP: "192.0.2.11", P2PID: "UID2", ENR: "enr"}, "hd", true, false)
	noIP := NewCamera(wyzeapi.CameraInfo{Name: "shed", Model: "HL_BC", MAC: "80482CAE6403", P2PID: "UID3", ENR: "enr"}, "hd", true, false)
	for _, cam := range []*Camera{bulb, flood, noIP} {
		mgr.cameras[cam.Name()] = cam
		mgr.registerStream(context.Background(), client, cam)
	}

	rec.mu.Lock()
	src := rec.put["porch_tutk"]
	_, floodLight := rec.put["yard_tutk"]
	_, shedLight := rec.put["shed_tutk"]
	rec.mu.Unlock()
	if !strings.HasPrefix(src, "wyze://192.0.2.10?") || !strings.Contains(src, "model=HL_BC") {
		t.Errorf("porch_tutk src = %q, want the TUTK URL", src)
	}
	if floodLight || shedLight {
		t.Error("light stream for a TUTK camera or a camera with no LAN IP")
	}
	if mgr.LightStream("porch") != "porch_tutk" || mgr.LightStream("yard") != "" || mgr.LightStream("shed") != "" {
		t.Errorf("LightStream: porch=%q yard=%q shed=%q", mgr.LightStream("porch"), mgr.LightStream("yard"), mgr.LightStream("shed"))
	}

	mgr.deleteStreams(context.Background(), client, "porch")
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if !slices.Contains(rec.deleted, "porch_tutk") {
		t.Errorf("deleted = %v, want porch_tutk", rec.deleted)
	}
	if mgr.LightStream("porch") != "" {
		t.Error("LightStream after delete")
	}
}
