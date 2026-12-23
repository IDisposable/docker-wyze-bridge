package wyzeapi

import (
	"fmt"
)

// RunAction sends a run_action command to a camera via the Wyze cloud API.
// A devicemgmt camera gets the command of that service.
func (c *Client) RunAction(cam CameraInfo, action string) error {
	if cam.UsesDeviceMgmt() {
		if err := c.deviceMgmtAction(cam, action); err != nil {
			return fmt.Errorf("devicemgmt %s: %w", action, err)
		}
		return nil
	}
	_, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		payload := authenticatedPayload(auth, "run_action")
		payload["action_params"] = map[string]any{}
		payload["action_key"] = action
		payload["instance_id"] = cam.MAC
		payload["provider_key"] = cam.Model
		payload["custom_string"] = ""
		return c.postJSON(c.WyzeURL+"/v2/auto/run_action", c.defaultHeaders(), payload)
	})
	if err != nil {
		return fmt.Errorf("run_action: %w", err)
	}
	return nil
}

// GetEventList fetches recent events for the given MAC addresses.
func (c *Client) GetEventList(macs []string, beginTimeMS, endTimeMS int64) ([]map[string]any, error) {
	// Deduplicate MACs
	macSet := make(map[string]bool)
	for _, m := range macs {
		macSet[m] = true
	}
	uniqueMACs := make([]string, 0, len(macSet))
	for m := range macSet {
		uniqueMACs = append(uniqueMACs, m)
	}

	resp, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		payload := authenticatedPayload(auth, "get_event_list")
		payload["count"] = 20
		payload["order_by"] = 1
		payload["begin_time"] = beginTimeMS
		payload["end_time"] = endTimeMS
		payload["device_id_list"] = uniqueMACs
		payload["event_value_list"] = []any{}
		payload["event_tag_list"] = []any{}
		sorted := sortDict(payload)
		headers := signPayloadHeaders(auth, "9319141212m2ik", sorted)
		return c.postRaw(c.CloudURL+"/v4/device/get_event_list", headers, sorted)
	})
	if err != nil {
		return nil, fmt.Errorf("get_event_list: %w", err)
	}

	eventList, ok := resp["event_list"].([]any)
	if !ok {
		return nil, nil
	}

	var result []map[string]any
	for _, e := range eventList {
		if m, ok := e.(map[string]any); ok {
			result = append(result, m)
		}
	}
	return result, nil
}
