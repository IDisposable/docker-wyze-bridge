package wyzeapi

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// FixKVSSignalingURL works around Wyze's get_streams double-encoding
// the AWS SigV4 query parameters in the KVS WebRTC signaling URL for
// some cameras (observed on the LD_CFP Floodlight Pro): the slashes
// /colons in X-Amz-Credential, X-Amz-ChannelARN, X-Amz-Security-Token
// come back as %252F/%253A/%252B instead of %2F/%3A/%2B. Sent
// verbatim, AWS rejects the websocket handshake with 403 "Credential
// must have exactly 5 slash-delimited elements".
//
// The tell-tale is a literal %25 (an encoded percent) — correctly
// single-encoded presigned URLs never contain one. When present,
// PathUnescape removes exactly one layer (and unlike QueryUnescape
// leaves '+' alone so base64 tokens survive). Otherwise the URL is
// returned untouched so non-double-encoded cameras (Doorbell Pro)
// stay correct.
func FixKVSSignalingURL(u string) string {
	if !strings.Contains(u, "%25") {
		return u
	}
	if dec, err := url.PathUnescape(u); err == nil {
		return dec
	}
	return u
}

// GetCameraList fetches the list of cameras from the Wyze API.
func (c *Client) GetCameraList() ([]CameraInfo, error) {
	return c.GetCameraListWithObserver(nil)
}

// GetCameraListWithObserver visits every raw record before exclusions and
// name disambiguation. Even a skipped device can make an alias ambiguous.
func (c *Client) GetCameraListWithObserver(note func(nickname, mac string, valid bool)) ([]CameraInfo, error) {
	resp, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		c.log.Info().Msg("fetching camera list from Wyze API")
		return c.postJSON(
			c.WyzeURL+"/v2/home_page/get_object_list",
			c.defaultHeaders(),
			authenticatedPayload(auth, "default"),
		)
	})
	if err != nil {
		return nil, fmt.Errorf("get_camera_list: %w", err)
	}

	deviceList, ok := resp["device_list"].([]any)
	if !ok {
		return nil, fmt.Errorf("get_camera_list: missing device_list in response")
	}

	byMAC := make(map[string]map[string]any, len(deviceList))
	for _, item := range deviceList {
		dev, ok := item.(map[string]any)
		if note != nil {
			note(getString(dev, "nickname"), getString(dev, "mac"), ok && dev != nil)
		}
		if ok {
			byMAC[strings.ToUpper(getString(dev, "mac"))] = dev
		}
	}

	var cameras []CameraInfo
	for _, item := range deviceList {
		dev, ok := item.(map[string]any)
		if !ok {
			continue
		}

		productType, _ := dev["product_type"].(string)
		productModel, _ := dev["product_model"].(string)
		nickname, _ := dev["nickname"].(string)

		// Accept Camera and Doorbell product types (TUTK-based devices).
		// Log all skipped devices so users can report missing device types.
		if !isSupportedProductType(productType) {
			c.log.Debug().
				Str("nickname", nickname).
				Str("product_type", productType).
				Str("product_model", productModel).
				Msg("skipping unsupported device type")
			continue
		}

		params, _ := dev["device_params"].(map[string]any)
		if params == nil {
			c.log.Debug().
				Str("nickname", nickname).
				Str("product_type", productType).
				Msg("skipping device with no device_params")
			continue
		}

		cam := CameraInfo{
			Nickname:    nickname,
			Model:       productModel,
			MAC:         strings.ToUpper(getString(dev, "mac")),
			ENR:         getString(dev, "enr"),
			FWVersion:   getString(dev, "firmware_ver"),
			ProductType: productType,
			ParentENR:   getString(dev, "parent_device_enr"),
			ParentMAC:   strings.ToUpper(getString(dev, "parent_device_mac")),
			LanIP:       getString(params, "ip"),
			P2PID:       getString(params, "p2p_id"),
			DTLS:        getInt(params, "dtls") != 0,
			ParentDTLS:  getInt(params, "main_device_dtls") != 0,
			Online:      true,
		}
		cam.Power = powerState(params)
		cam.Dongle = getString(params, "dongle_product_model")
		cam.SignalStrength = optInt(params, "signal_strength")
		cam.RSSI = optInt(params, "rssi")
		if cam.HasBattery() {
			cam.Battery = optInt(params, "electricity")
		}

		// Extract thumbnail
		if thumbs, ok := params["camera_thumbnails"].(map[string]any); ok {
			cam.Thumbnail = getString(thumbs, "thumbnails_url")
		}

		resolveBaseStation(&cam, byMAC)

		// LAN-direct Gwell cameras (e.g. GW_DUO) get no LAN IP from the
		// Wyze cloud. GWELL_LAN_IPS lets the operator pin them so the
		// gwell-proxy establishes a LAN-direct session instead of the
		// lossy relay.
		if cam.LanIP == "" {
			if ip := gwellLanIPOverride(cam.MAC); ip != "" {
				cam.LanIP = ip
				cam.LanIPFixed = true
			}
		}

		// Generate normalized name
		cam.Name = cam.NormalizedName()

		// Log all discovered devices at debug level for diagnostics
		c.log.Debug().
			Str("nickname", cam.Nickname).
			Str("model", cam.Model).
			Str("mac", cam.MAC).
			Str("ip", cam.LanIP).
			Str("p2p_id", cam.P2PID).
			Str("product_type", productType).
			Bool("dtls", cam.DTLS).
			Str("fw", cam.FWVersion).
			Msg("discovered device")

		// Skip devices missing required P2P fields. The field set is
		// protocol-specific:
		//  - TUTK cameras: need P2PID + LanIP + ENR + MAC + Model.
		//    LanIP comes straight from the Wyze cloud response and is
		//    non-empty for online cameras.
		//  - Gwell cameras (GW_ models): Wyze returns an empty LanIP;
		//    gwell-proxy finds the IP during P2P discovery. P2PID is the
		//    device MAC, and no ENR is used. Require MAC + Model only.
		//  - WebRTC/KVS cameras (LD_CFP Floodlight Pro, GW_BE1, AN_RDB1):
		//    Wyze serves them per-session via get_streams; no LAN IP or
		//    useful P2PID. Require MAC + Model only.
		//  - Lake cameras: the same, over Agora.
		var missing bool
		switch {
		case cam.IsGwell(), cam.IsLakeStreamer(), cam.IsWebRTCStreamer():
			missing = cam.MAC == "" || cam.Model == ""
		default:
			missing = cam.P2PID == "" || cam.LanIP == "" || cam.ENR == "" || cam.MAC == "" || cam.Model == ""
		}
		if missing {
			ev := c.log.Debug()
			if c.firstMissingP2P(cam, true) {
				ev = c.log.Warn()
			}
			ev.
				Str("nickname", cam.Nickname).
				Str("model", cam.Model).
				Str("product_type", productType).
				Str("ip", cam.LanIP).
				Str("p2p_id", cam.P2PID).
				Bool("has_enr", cam.ENR != "").
				Bool("gwell", cam.IsGwell()).
				Msg("skipping device with missing P2P params")
			continue
		}
		c.firstMissingP2P(cam, false)

		cameras = append(cameras, cam)
	}

	for _, cam := range DisambiguateNames(cameras) {
		c.log.Warn().
			Str("nickname", cam.Nickname).
			Str("mac", cam.MAC).
			Str("name", cam.Name).
			Msg("camera nickname is shared with another camera; using a MAC-suffixed name")
	}

	c.log.Info().Int("count", len(cameras)).Msg("cameras discovered")
	return cameras, nil
}

// firstMissingP2P records whether cam is missing P2P params and reports
// true when it was not missing at the previous discovery.
func (c *Client) firstMissingP2P(cam CameraInfo, missing bool) bool {
	key := cam.MAC
	if key == "" {
		key = cam.Model + "|" + cam.Nickname
	}
	c.missingP2PMu.Lock()
	defer c.missingP2PMu.Unlock()
	if !missing {
		delete(c.warnedMissingP2P, key)
		return false
	}
	if c.warnedMissingP2P[key] {
		return false
	}
	if c.warnedMissingP2P == nil {
		c.warnedMissingP2P = make(map[string]bool)
	}
	c.warnedMissingP2P[key] = true
	return true
}

// DisambiguateNames makes every CameraInfo.Name unique. The registry,
// go2rtc stream names, RTSP paths and HA entity ids all key on Name,
// so two cameras whose nicknames normalize to the same string would
// otherwise collapse into one entry that flips between the physical
// cameras on every discovery. Every member of a colliding group gets
// "_" + the last four hex digits of its MAC (front_porch_ca02); none
// keeps the bare name, so adding a third camera later can't silently
// steal it. Cameras with unique nicknames are untouched. Returns the
// renamed entries so the caller can log them.
func DisambiguateNames(cameras []CameraInfo) []CameraInfo {
	byName := make(map[string][]int, len(cameras))
	for i, cam := range cameras {
		byName[cam.Name] = append(byName[cam.Name], i)
	}
	var renamed []CameraInfo
	for _, idxs := range byName {
		if len(idxs) < 2 {
			continue
		}
		for n, i := range idxs {
			cameras[i].Name = cameras[i].Name + "_" + macSuffix(cameras[i].MAC, n+1)
			renamed = append(renamed, cameras[i])
		}
	}
	return renamed
}

// macSuffix returns the last four hex digits of a MAC in lowercase, or
// an ordinal when the MAC is too short to be useful.
func macSuffix(mac string, ordinal int) string {
	hexOnly := strings.Map(func(r rune) rune {
		if strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return r
		}
		return -1
	}, mac)
	if len(hexOnly) < 4 {
		return strconv.Itoa(ordinal)
	}
	return strings.ToLower(hexOnly[len(hexOnly)-4:])
}

// SetProperty sets a device property via the Wyze cloud API. A devicemgmt
// camera gets the setting that takes the place of the P-id.
func (c *Client) SetProperty(cam CameraInfo, pid, pvalue string) error {
	if cam.UsesDeviceMgmt() {
		return c.deviceMgmtSet(cam, strings.ToUpper(pid), pvalue)
	}
	_, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		payload := authenticatedPayload(auth, "set_device_Info")
		payload["device_mac"] = cam.MAC
		payload["device_model"] = cam.Model
		payload["pid"] = strings.ToUpper(pid)
		payload["pvalue"] = pvalue
		return c.postJSON(c.WyzeURL+"/v2/device/set_property", c.defaultHeaders(), payload)
	})
	if err != nil {
		return fmt.Errorf("set_property: %w", err)
	}
	return nil
}

// GetPropertyList reads all of a device's cloud properties, by P-id,
// with get_property_list and an empty target_pid_list, as wyzeapy does.
func (c *Client) GetPropertyList(cam CameraInfo) (map[string]string, error) {
	resp, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		payload := authenticatedPayload(auth, "get_property_list")
		payload["device_mac"] = cam.MAC
		payload["device_model"] = cam.Model
		payload["target_pid_list"] = []string{}
		return c.postJSON(c.WyzeURL+"/v2/device/get_property_list", c.defaultHeaders(), payload)
	})
	if err != nil {
		return nil, fmt.Errorf("get_property_list: %w", err)
	}
	list, _ := resp["property_list"].([]any)
	props := make(map[string]string, len(list))
	for _, item := range list {
		p, ok := item.(map[string]any)
		if !ok {
			continue
		}
		pid := strings.ToUpper(getString(p, "pid"))
		if pid == "" {
			continue
		}
		switch v := p["value"].(type) {
		case string:
			props[pid] = v
		case float64:
			props[pid] = strconv.FormatFloat(v, 'f', -1, 64)
		}
	}
	return props, nil
}

// GetDeviceInfo fetches device properties from the Wyze cloud API.
func (c *Client) GetDeviceInfo(cam CameraInfo) ([]map[string]any, error) {
	resp, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		payload := authenticatedPayload(auth, "get_device_Info")
		payload["device_mac"] = cam.MAC
		payload["device_model"] = cam.Model
		return c.postJSON(c.WyzeURL+"/v2/device/get_device_Info", c.defaultHeaders(), payload)
	})
	if err != nil {
		return nil, fmt.Errorf("get_device_info: %w", err)
	}

	propList, ok := resp["property_list"].([]any)
	if !ok {
		return nil, nil
	}

	var result []map[string]any
	for _, p := range propList {
		if m, ok := p.(map[string]any); ok {
			result = append(result, m)
		}
	}
	return result, nil
}

// isSupportedProductType returns true for device types that use TUTK P2P
// and can be streamed via go2rtc. We accept "Camera" and "Doorbell" —
// doorbells like WYZEDB3 are TUTK-based and go2rtc already handles them.
// resolveBaseStation points a camera that sits on its base station's
// own Wi-Fi (Wyze Cam Outdoor v1 behind a WVODB1) at the base station:
// it shares the camera's P2P UID and terminates DTLS. ParentMAC and
// ParentENR stay set only when the base station is on the LAN, so
// StreamURL emits parent_mac/parent_enr only for those cameras.
func resolveBaseStation(cam *CameraInfo, byMAC map[string]map[string]any) {
	parent := byMAC[cam.ParentMAC]
	var parentParams map[string]any
	if parent != nil {
		parentParams, _ = parent["device_params"].(map[string]any)
	}
	parentIP := getString(parentParams, "ip")
	if cam.ParentMAC == "" || parentIP == "" {
		cam.ParentMAC, cam.ParentENR = "", ""
		return
	}
	cam.LanIP = parentIP
	cam.DTLS = cam.ParentDTLS
	if cam.ParentENR == "" {
		cam.ParentENR = getString(parent, "enr")
	}
}

func isSupportedProductType(pt string) bool {
	switch pt {
	case "Camera", "Doorbell":
		return true
	}
	return false
}

func getString(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// optInt reads a number, or a numeric string, at key; nil when absent.
func optInt(m map[string]any, key string) *int {
	var n int
	switch v := m[key].(type) {
	case float64:
		n = int(v)
	case string:
		var err error
		if n, err = strconv.Atoi(strings.TrimSpace(v)); err != nil {
			return nil
		}
	default:
		return nil
	}
	return &n
}

func getInt(m map[string]any, key string) int {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case float64:
			return int(n)
		case int:
			return n
		}
	}
	return 0
}

// GetCameraStream calls /v4/camera/get_streams to mint a Wyze KVS WebRTC
// signaling URL + ICE servers for a camera. Consumed by the shim handler
// at /internal/wyze/webrtc/<cam> which go2rtc's native #format=wyze
// source fetches when it needs to start a stream. Returns the raw
// response map; shape:
//
//	{"code":"1","data":[{"params":{"signaling_url":"wss://...",
//	                              "ice_servers":[{"url":"...","username":"...","credential":"..."}],
//	                              "auth_token":""}}]}
func (c *Client) GetCameraStream(cam CameraInfo) (map[string]any, error) {
	resp, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		payload := map[string]any{
			"device_list": []any{
				map[string]any{
					"device_id":    cam.MAC,
					"device_model": cam.Model,
					"provider":     "webrtc",
					"parameters":   map[string]any{"use_trickle": true},
				},
			},
			"nonce": time.Now().UnixMilli(),
		}
		sorted := sortDict(payload)
		headers := signPayloadHeaders(auth, "9319141212m2ik", sorted)
		// Wyze's v4 front door also checks lowercase `authorization`; the
		// HMAC-signed `access_token` header alone isn't enough.
		headers["authorization"] = auth.AccessToken
		return c.postRaw(c.NewWyzeURL+"/v4/camera/get_streams", headers, sorted)
	})
	if err != nil {
		return nil, fmt.Errorf("get_streams: %w", err)
	}
	return resp, nil
}

// gwellLanIPOverride returns an operator-pinned LAN IP for a Gwell
// camera whose LAN IP the Wyze cloud does not report (e.g. GW_DUO).
// Configured via GWELL_LAN_IPS, formatted "ID=IP,ID=IP". ID is the
// full device id (GW_GC1_80482C8E1563) or the bare 12-hex MAC after
// the model prefix (80482C8E1563). Case, colons and dashes are ignored.
func gwellLanIPOverride(mac string) string {
	raw := os.Getenv("GWELL_LAN_IPS")
	if raw == "" {
		return ""
	}
	full := normalizeDeviceID(mac)
	bare := full
	if i := strings.LastIndexByte(full, '_'); i >= 0 {
		bare = full[i+1:]
	}
	for pair := range strings.SplitSeq(raw, ",") {
		kv := strings.SplitN(strings.TrimSpace(pair), "=", 2)
		if len(kv) != 2 {
			continue
		}
		if id := normalizeDeviceID(kv[0]); id != "" && (id == full || id == bare) {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}

func normalizeDeviceID(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	return strings.NewReplacer(":", "", "-", "").Replace(s)
}

// powerState reads device_params.power_switch: 1 is on, 0 is off.
func powerState(params map[string]any) string {
	var n int
	switch v := params["power_switch"].(type) {
	case float64:
		n = int(v)
	case string:
		var err error
		if n, err = strconv.Atoi(v); err != nil {
			return ""
		}
	default:
		return ""
	}
	switch n {
	case 1:
		return "on"
	case 0:
		return "off"
	}
	return ""
}
