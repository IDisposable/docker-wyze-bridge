package wyzeapi

import "fmt"

// KVSStreamConfig is the typed result of GetCameraKVSConfig — the
// Wyze KVS WebRTC signaling URL + ICE servers + auth token for one
// camera, parsed out of the raw /v4/camera/get_streams response.
type KVSStreamConfig struct {
	SignalingURL string
	IceServers   []KVSIceServer
	AuthToken    string
}

// KVSIceServer is a single STUN/TURN entry in the KVS config.
type KVSIceServer struct {
	URL        string
	Username   string
	Credential string
}

// GetCameraKVSConfig calls GetCameraStream and parses the response
// into a typed KVSStreamConfig. Callers (the webui KVS shim) get a
// stable shape and don't have to navigate the nested-map structure.
//
// A model with WebRTCWakeup is woken first. The command also turns the
// camera on, so a camera that the user turned off does not get it.
func (c *Client) GetCameraKVSConfig(cam CameraInfo) (*KVSStreamConfig, error) {
	if ModelSpecFor(cam.Model).WebRTCWakeup && cam.Power != "off" {
		if err := c.RunAction(cam, "power_on"); err != nil {
			// The camera can be awake already.
			c.log.Warn().Err(err).Str("cam", cam.Name).Msg("webrtc: camera wakeup failed")
		}
	}
	resp, err := c.GetCameraStream(cam)
	if err != nil {
		return nil, err
	}
	dataList, ok := resp["data"].([]any)
	if !ok {
		return nil, fmt.Errorf("get_streams: missing data array in response")
	}
	if len(dataList) == 0 {
		return nil, fmt.Errorf("get_streams: no stream returned for %s", cam.MAC)
	}
	first, ok := dataList[0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("get_streams: data[0] is not an object")
	}
	params, ok := first["params"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("get_streams: data[0].params missing")
	}
	signalingURL, _ := params["signaling_url"].(string)
	if signalingURL == "" {
		return nil, fmt.Errorf("get_streams: empty signaling_url")
	}
	// Wyze double-encodes the SigV4 query params on some cameras
	// (LD_CFP); undo it or AWS KVS rejects the handshake with 403.
	signalingURL = FixKVSSignalingURL(signalingURL)
	authToken, _ := params["auth_token"].(string)

	var ice []KVSIceServer
	if rawList, ok := params["ice_servers"].([]any); ok {
		for _, raw := range rawList {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			s := KVSIceServer{}
			s.URL, _ = m["url"].(string)
			s.Username, _ = m["username"].(string)
			s.Credential, _ = m["credential"].(string)
			if s.URL != "" {
				ice = append(ice, s)
			}
		}
	}
	return &KVSStreamConfig{
		SignalingURL: signalingURL,
		IceServers:   ice,
		AuthToken:    authToken,
	}, nil
}
