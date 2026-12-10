package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

func (f *fakeCloud) MovePTZ(cam wyzeapi.CameraInfo, direction string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.ptz = append(f.ptz, cam.Name+":"+direction)
	return nil
}

func TestHandleAPICameraAction_CruisePoints(t *testing.T) {
	srv, _ := testServer(t)
	cloud := &fakeCloud{cruise: []wyzeapi.CruisePoint{{Vertical: 8, Horizontal: 120, WaitSeconds: 10}}}
	srv.cloud = cloud
	cam := injectStreamingCamera(srv, "kitchen")
	info := cam.GetInfo()
	info.Model = "HL_PAN3"
	info.DTLS = true
	cam.UpdateInfo(info)

	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest(http.MethodGet, "/api/cameras/kitchen/cruise-points", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"horizontal":120`) {
		t.Fatalf("GET cruise points status=%d body=%s", w.Code, w.Body.String())
	}

	for _, action := range []string{"save", "goto"} {
		body := `{"action":"` + action + `","slot":1}`
		w = httptest.NewRecorder()
		srv.handleAPICameraAction(w, httptest.NewRequest(http.MethodPost, "/api/cameras/kitchen/cruise-points", strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", action, w.Code, w.Body.String())
		}
	}
	if len(cloud.cruiseOps) != 2 || cloud.cruiseOps[0] != "save:kitchen:1" || cloud.cruiseOps[1] != "goto:kitchen:1" {
		t.Errorf("cruise point commands = %v", cloud.cruiseOps)
	}

	w = httptest.NewRecorder()
	srv.handleAPICameraAction(w, httptest.NewRequest(http.MethodPost, "/api/cameras/kitchen/cruise-points", strings.NewReader(`{"action":"goto","slot":5}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid slot status=%d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandleAPICameraAction_CruisePointsRejectsUnsupportedCamera(t *testing.T) {
	srv, _ := testServer(t)
	cloud := &fakeCloud{}
	srv.cloud = cloud
	injectStreamingCamera(srv, "kitchen")

	req := httptest.NewRequest(http.MethodGet, "/api/cameras/kitchen/cruise-points", nil)
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusConflict)
	}
	if len(cloud.cruiseOps) != 0 {
		t.Errorf("unsupported camera reached the commander: %v", cloud.cruiseOps)
	}
}

func TestHandleAPICameraAction_PTZ(t *testing.T) {
	srv, _ := testServer(t)
	cloud := &fakeCloud{}
	srv.cloud = cloud
	cam := injectStreamingCamera(srv, "kitchen")
	info := cam.GetInfo()
	info.Model = "HL_PAN3"
	info.DTLS = true
	cam.UpdateInfo(info)

	req := httptest.NewRequest(http.MethodPost, "/api/cameras/kitchen/ptz", strings.NewReader(`{"direction":"left"}`))
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if len(cloud.ptz) != 1 || cloud.ptz[0] != "kitchen:left" {
		t.Errorf("PTZ commands = %v", cloud.ptz)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/cameras/kitchen/ptz", strings.NewReader(`{"direction":"diagonal"}`))
	w = httptest.NewRecorder()
	srv.handleAPICameraAction(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid direction status = %d, want %d", w.Code, http.StatusBadRequest)
	}
	if len(cloud.ptz) != 1 {
		t.Errorf("invalid PTZ direction reached the commander: %v", cloud.ptz)
	}
}

func TestHandleAPICameraAction_PTZRejectsUnsupportedCamera(t *testing.T) {
	srv, _ := testServer(t)
	cloud := &fakeCloud{}
	srv.cloud = cloud
	injectStreamingCamera(srv, "kitchen")

	req := httptest.NewRequest(http.MethodPost, "/api/cameras/kitchen/ptz", strings.NewReader(`{"direction":"left"}`))
	w := httptest.NewRecorder()
	srv.handleAPICameraAction(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusConflict)
	}
	if len(cloud.ptz) != 0 {
		t.Errorf("unsupported camera reached the commander: %v", cloud.ptz)
	}
}

func TestRenderCamera_PTZControlsAreGated(t *testing.T) {
	srv, _ := testServer(t)
	cam := injectStreamingCamera(srv, "kitchen")
	info := cam.GetInfo()
	info.Model = "HL_PAN3"
	info.DTLS = true
	cam.UpdateInfo(info)

	w := httptest.NewRecorder()
	srv.handleCameraPage(w, httptest.NewRequest(http.MethodGet, "/camera/kitchen", nil))
	if !strings.Contains(w.Body.String(), `data-direction="up"`) {
		t.Fatal("PTZ controls are missing for a supported Pan camera")
	}
	if !strings.Contains(w.Body.String(), "Pan / tilt (hold, auto-stops after 1.5s)") {
		t.Fatal("PTZ controls are missing the bounded hold-to-move label")
	}
	if !strings.Contains(w.Body.String(), `class="ptz-status" aria-live="assertive"`) {
		t.Fatal("PTZ controls are missing an accessible stop-failure status")
	}
	if !strings.Contains(w.Body.String(), `data-cruise-cam="kitchen"`) {
		t.Fatal("cruise point controls are missing for a supported Pan camera")
	}

	cam.SetForceWebRTC(true)
	w = httptest.NewRecorder()
	srv.handleCameraPage(w, httptest.NewRequest(http.MethodGet, "/camera/kitchen", nil))
	if strings.Contains(w.Body.String(), `class="ptz-btn"`) || strings.Contains(w.Body.String(), `data-cruise-cam=`) {
		t.Fatal("PTZ or cruise point controls rendered for a camera forced onto WebRTC")
	}
}

// TestRenderCamera_PTZHoldLabelTracksTheDwell keeps the caption aligned with the
// behaviour: a held press is released by the bridge once PTZ_AUTO_STOP elapses,
// so the UI has to say how long a press can run instead of implying an
// unbounded hold.
func TestRenderCamera_PTZHoldLabelTracksTheDwell(t *testing.T) {
	srv, _ := testServer(t)
	cam := injectStreamingCamera(srv, "pantry")
	info := cam.GetInfo()
	info.Model = "HL_PAN3"
	info.DTLS = true
	cam.UpdateInfo(info)
	body := func() string {
		w := httptest.NewRecorder()
		srv.handleCameraPage(w, httptest.NewRequest(http.MethodGet, "/camera/pantry", nil))
		return w.Body.String()
	}

	t.Setenv("PTZ_AUTO_STOP", "750ms")
	if !strings.Contains(body(), "Pan / tilt (hold, auto-stops after 750ms)") {
		t.Fatal("the caption does not name the configured PTZ_AUTO_STOP dwell")
	}

	// Zero disables the safety net, so the caption must stop promising a
	// self-release the bridge will not perform.
	t.Setenv("PTZ_AUTO_STOP", "0")
	if !strings.Contains(body(), "Pan / tilt (hold)</span>") {
		t.Fatal("a disabled dwell still advertises an auto-stop the bridge will not send")
	}
}
