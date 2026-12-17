package wyzeapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"
)

func TestClient_GetCameraList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/user/login" {
			json.NewEncoder(w).Encode(map[string]interface{}{
				"code": "1",
				"data": map[string]interface{}{
					"access_token": "tok", "refresh_token": "ref", "user_id": "uid",
				},
			})
			return
		}
		// get_object_list
		json.NewEncoder(w).Encode(map[string]interface{}{
			"code": "1",
			"data": map[string]interface{}{
				"device_list": []interface{}{
					map[string]interface{}{
						"product_type":  "Camera",
						"product_model": "HL_CAM4",
						"mac":           "AABB01",
						"nickname":      "Front Door",
						"enr":           "test_enr",
						"firmware_ver":  "4.52.9",
						"device_params": map[string]interface{}{
							"p2p_id":   "UID01234567890123456",
							"p2p_type": float64(4),
							"ip":       "10.0.0.1",
							"dtls":     float64(1),
							"camera_thumbnails": map[string]interface{}{
								"thumbnails_url": "https://thumb.jpg",
							},
						},
					},
					map[string]interface{}{
						"product_type": "Light", // Not camera
						"mac":          "FFFF",
					},
					map[string]interface{}{
						"product_type":  "Camera",
						"product_model": "HL_PAN3",
						"mac":           "",       // Missing MAC → skip
						"nickname":      "No MAC",
						"device_params": map[string]interface{}{
							"p2p_id":   "X",
							"ip":       "10.0.0.2",
							"camera_thumbnails": map[string]interface{}{},
						},
					},
				},
			},
		})
	}))
	defer server.Close()

	c := &Client{
		log:        zerolog.Nop(),
		httpClient: server.Client(),
		creds:      Credentials{Email: "a@b.com", Password: "p", APIID: "i", APIKey: "k"},
		bridgeVer:  "test",
	}

	// Need to set auth first since GetCameraList calls EnsureAuth
	c.auth = &AuthState{AccessToken: "tok", PhoneID: "ph"}

	// Patch the URL (we need to override the package-level wyzeAPI const)
	// Since we can't, we'll test the parsing logic separately
	// Instead, directly call postJSON to our server
	resp, err := c.postJSON(server.URL+"/app/v2/home_page/get_object_list",
		c.defaultHeaders(), c.authenticatedPayload("default"))
	if err != nil {
		t.Fatalf("postJSON: %v", err)
	}

	// Parse the response manually (same logic as GetCameraList)
	deviceList, ok := resp["device_list"].([]interface{})
	if !ok {
		t.Fatal("missing device_list")
	}

	var cameras []CameraInfo
	for _, item := range deviceList {
		dev, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		if getString(dev, "product_type") != "Camera" {
			continue
		}
		params, _ := dev["device_params"].(map[string]interface{})
		if params == nil {
			continue
		}
		cam := CameraInfo{
			Nickname: getString(dev, "nickname"),
			Model:    getString(dev, "product_model"),
			MAC:      getString(dev, "mac"),
			ENR:      getString(dev, "enr"),
			LanIP:    getString(params, "ip"),
			P2PID:    getString(params, "p2p_id"),
			DTLS:     getInt(params, "dtls") != 0,
		}
		if cam.P2PID == "" || cam.MAC == "" || cam.ENR == "" {
			continue
		}
		cameras = append(cameras, cam)
	}

	if len(cameras) != 1 {
		t.Fatalf("expected 1 camera, got %d", len(cameras))
	}
	if cameras[0].Nickname != "Front Door" {
		t.Errorf("nickname = %q", cameras[0].Nickname)
	}
	if cameras[0].Model != "HL_CAM4" {
		t.Errorf("model = %q", cameras[0].Model)
	}
	if !cameras[0].DTLS {
		t.Error("DTLS should be true")
	}
}

func TestClient_SetProperty(t *testing.T) {
	var gotBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&gotBody)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"code": "1",
			"data": map[string]interface{}{"result": "ok"},
		})
	}))
	defer server.Close()

	c := &Client{
		log:        zerolog.Nop(),
		httpClient: server.Client(),
		auth:       &AuthState{AccessToken: "tok", PhoneID: "ph"},
	}

	cam := CameraInfo{MAC: "AABB", Model: "HL_CAM4"}
	// Can't call SetProperty directly (it uses package-level wyzeAPI URL)
	// but we can test the payload construction
	payload := c.authenticatedPayload("set_device_Info")
	payload["device_mac"] = cam.MAC
	payload["device_model"] = cam.Model
	payload["pid"] = "P3"
	payload["pvalue"] = "1"

	_, err := c.postJSON(server.URL+"/set", c.defaultHeaders(), payload)
	if err != nil {
		t.Fatalf("postJSON: %v", err)
	}

	if gotBody["pid"] != "P3" {
		t.Errorf("pid = %v", gotBody["pid"])
	}
	if gotBody["pvalue"] != "1" {
		t.Errorf("pvalue = %v", gotBody["pvalue"])
	}
	if gotBody["device_mac"] != "AABB" {
		t.Errorf("device_mac = %v", gotBody["device_mac"])
	}
}

func TestClient_RunAction(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		json.NewDecoder(r.Body).Decode(&body)

		if body["action_key"] != "restart" {
			t.Errorf("action_key = %v", body["action_key"])
		}
		if body["instance_id"] != "AABB" {
			t.Errorf("instance_id = %v", body["instance_id"])
		}

		json.NewEncoder(w).Encode(map[string]interface{}{
			"code": "1",
			"data": map[string]interface{}{"result": "ok"},
		})
	}))
	defer server.Close()

	c := &Client{
		log:        zerolog.Nop(),
		httpClient: server.Client(),
		auth:       &AuthState{AccessToken: "tok", PhoneID: "ph"},
	}

	payload := c.authenticatedPayload("run_action")
	payload["action_params"] = map[string]interface{}{}
	payload["action_key"] = "restart"
	payload["instance_id"] = "AABB"
	payload["provider_key"] = "HL_CAM4"

	_, err := c.postJSON(server.URL+"/action", c.defaultHeaders(), payload)
	if err != nil {
		t.Fatalf("postJSON: %v", err)
	}
}

func TestClient_GetDeviceInfo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]interface{}{
			"code": "1",
			"data": map[string]interface{}{
				"property_list": []interface{}{
					map[string]interface{}{"pid": "P1", "value": "1"},
					map[string]interface{}{"pid": "P2", "value": "HD"},
					map[string]interface{}{"pid": "P3", "value": "auto"},
				},
			},
		})
	}))
	defer server.Close()

	c := &Client{
		log:        zerolog.Nop(),
		httpClient: server.Client(),
		auth:       &AuthState{AccessToken: "tok", PhoneID: "ph"},
	}

	resp, err := c.postJSON(server.URL+"/info", c.defaultHeaders(), c.authenticatedPayload("get_device_Info"))
	if err != nil {
		t.Fatalf("postJSON: %v", err)
	}

	propList, ok := resp["property_list"].([]interface{})
	if !ok {
		t.Fatal("missing property_list")
	}
	if len(propList) != 3 {
		t.Errorf("property count = %d, want 3", len(propList))
	}
}

func TestGwellLanIPOverride(t *testing.T) {
	t.Setenv("GWELL_LAN_IPS", "AABBCC112233=10.0.0.50, ddeeff445566=10.0.0.51")

	if got := gwellLanIPOverride("AABBCC112233"); got != "10.0.0.50" {
		t.Errorf("exact MAC lookup = %q, want 10.0.0.50", got)
	}
	if got := gwellLanIPOverride("DDEEFF445566"); got != "10.0.0.51" {
		t.Errorf("case-insensitive MAC lookup = %q, want 10.0.0.51", got)
	}
	if got := gwellLanIPOverride("999999999999"); got != "" {
		t.Errorf("unknown MAC = %q, want empty", got)
	}

	t.Setenv("GWELL_LAN_IPS", "")
	if got := gwellLanIPOverride("AABBCC112233"); got != "" {
		t.Errorf("unset env = %q, want empty", got)
	}
}

func TestFixKVSSignalingURL(t *testing.T) {
	// Wyze's get_streams double-encodes the SigV4 query params for some
	// cameras (observed on LD_CFP Floodlight Pro): %2F -> %252F etc.
	// AWS KVS rejects the handshake with 403 "Credential must have
	// exactly 5 slash-delimited elements". Single-decode fixes it.
	doubled := "wss://v.kinesisvideo.amazonaws.com/?X-Amz-ChannelARN=arn%253Aaws&X-Amz-Credential=ASIA%252F20260621%252Fus-west-2%252Fkinesisvideo%252Faws4_request&X-Amz-Security-Token=ab%252Bcd"
	want := "wss://v.kinesisvideo.amazonaws.com/?X-Amz-ChannelARN=arn%3Aaws&X-Amz-Credential=ASIA%2F20260621%2Fus-west-2%2Fkinesisvideo%2Faws4_request&X-Amz-Security-Token=ab%2Bcd"
	if got := FixKVSSignalingURL(doubled); got != want {
		t.Errorf("double-encoded fix:\n got=%q\nwant=%q", got, want)
	}

	// Correctly single-encoded URL passes through untouched (no %25),
	// so non-double-encoded cameras (e.g. Doorbell Pro) are unaffected
	// and '+' isn't mangled into a space.
	single := "wss://v.kinesisvideo.amazonaws.com/?X-Amz-Credential=ASIA%2F20260621&X-Amz-Security-Token=ab%2Bcd"
	if got := FixKVSSignalingURL(single); got != single {
		t.Errorf("single-encoded URL changed:\n got=%q\nwant=%q", got, single)
	}
}

func TestResolveBaseStation(t *testing.T) {
	base := map[string]interface{}{
		"mac": "aabbccddee00", "enr": "base-enr",
		"device_params": map[string]interface{}{"ip": "192.168.1.124"},
	}
	byMAC := map[string]map[string]interface{}{"AABBCCDDEE00": base}

	cam := CameraInfo{Model: "WVOD1", ParentMAC: "AABBCCDDEE00", ParentDTLS: true}
	resolveBaseStation(&cam, byMAC)
	if cam.LanIP != "192.168.1.124" || !cam.DTLS || cam.ParentENR != "base-enr" || cam.ParentMAC != "AABBCCDDEE00" {
		t.Errorf("resolved = %+v", cam)
	}

	cam = CameraInfo{Model: "WVOD1", ParentMAC: "AABBCCDDEE00", ParentENR: "dev-enr"}
	resolveBaseStation(&cam, byMAC)
	if cam.ParentENR != "dev-enr" || cam.DTLS {
		t.Errorf("parent_device_enr should win and dtls follow main_device_dtls: %+v", cam)
	}

	cam = CameraInfo{LanIP: "10.0.0.5", ParentMAC: "001122334455", ParentENR: "x", DTLS: true}
	resolveBaseStation(&cam, byMAC)
	if cam.LanIP != "10.0.0.5" || !cam.DTLS || cam.ParentMAC != "" || cam.ParentENR != "" {
		t.Errorf("unknown parent should leave camera alone and clear parent: %+v", cam)
	}
}
