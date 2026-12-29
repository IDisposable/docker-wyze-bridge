package wyzeapi

import (
	"fmt"
	"maps"
	"slices"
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
	return c.runAction(cam, action, map[string]any{})
}

func (c *Client) runAction(cam CameraInfo, action string, params map[string]any) error {
	_, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		payload := authenticatedPayload(auth, "run_action")
		payload["action_params"] = params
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

	return c.postEvents("get_event_list", map[string]any{
		"count":            20,
		"order_by":         1,
		"begin_time":       beginTimeMS,
		"end_time":         endTimeMS,
		"device_id_list":   uniqueMACs,
		"event_value_list": []any{},
		"event_tag_list":   []any{},
	})
}

// maxEventIDs is how many events GetEventsByID asks for per request. Wyze
// refuses a request with too many.
const maxEventIDs = 50

// GetEventsByID fetches the events with these IDs. Wyze leaves out the ones
// that it does not know.
func (c *Client) GetEventsByID(ids []string) ([]map[string]any, error) {
	var result []map[string]any
	for chunk := range slices.Chunk(ids, maxEventIDs) {
		events, err := c.postEvents("get-event-list-by-ids", map[string]any{"event_id_list": chunk})
		if err != nil {
			return nil, err
		}
		result = append(result, events...)
	}
	return result, nil
}

func (c *Client) postEvents(endpoint string, params map[string]any) ([]map[string]any, error) {
	resp, err := c.withFreshAuth(func(auth *AuthState) (map[string]any, error) {
		payload := authenticatedPayload(auth, "get_event_list")
		maps.Copy(payload, params)
		sorted := sortDict(payload)
		headers := signPayloadHeaders(auth, "9319141212m2ik", sorted)
		return c.postRaw(c.CloudURL+"/v4/device/"+endpoint, headers, sorted)
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", endpoint, err)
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
