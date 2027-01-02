package mqtt

import (
	"encoding/json"
	"fmt"

	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// FormatCameraState returns the MQTT state string for a camera.
func FormatCameraState(cam *camera.Camera) string {
	if cam.GetState() == camera.StateStreaming {
		return "connected"
	}
	return "disconnected"
}

// FormatCameraInfoJSON returns the camera_info JSON payload.
func FormatCameraInfoJSON(info wyzeapi.CameraInfo) string {
	data := map[string]string{
		"ip":         info.LanIP,
		"model":      info.Model,
		"fw_version": info.FWVersion,
		"mac":        info.MAC,
	}
	b, _ := json.Marshal(data)
	return string(b)
}

// FormatStreamInfoJSON returns the stream_info JSON payload.
func FormatStreamInfoJSON(bridgeIP, name string) string {
	data := map[string]string{
		"rtsp_url":   fmt.Sprintf("rtsp://%s:8554/%s", bridgeIP, name),
		"webrtc_url": fmt.Sprintf("http://%s:8889/%s", bridgeIP, name),
		"hls_url":    fmt.Sprintf("http://%s:1984/api/stream.m3u8?src=%s", bridgeIP, name),
	}
	b, _ := json.Marshal(data)
	return string(b)
}

// CameraStateTopic returns the full topic for a camera's state.
func CameraStateTopic(baseTopic, camName string) string {
	return fmt.Sprintf("%s/%s/state", baseTopic, camName)
}

// CameraPropertyTopic returns the topic for a camera property.
func CameraPropertyTopic(baseTopic, camName, property string) string {
	return fmt.Sprintf("%s/%s/%s", baseTopic, camName, property)
}

// BridgeStateTopic returns the bridge LWT topic.
func BridgeStateTopic(baseTopic string) string {
	return fmt.Sprintf("%s/bridge/state", baseTopic)
}
