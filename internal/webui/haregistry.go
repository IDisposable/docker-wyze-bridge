package webui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// haEntityIDs maps "<domain>\x00<unique_id>" to the entity ID that HA
// registered for an MQTT entity.
type haEntityIDs map[string]string

func haEntityKey(domain, uniqueID string) string { return domain + "\x00" + uniqueID }

// fetchMQTTEntityIDs reads HA's entity registry over the Core websocket
// API, through the Supervisor proxy. The add-on needs homeassistant_api.
func fetchMQTTEntityIDs(ctx context.Context, wsURL, token string) (haEntityIDs, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.NetConn().SetDeadline(dl)
	}

	var msg struct {
		Type    string `json:"type"`
		Success bool   `json:"success"`
		Message string `json:"message"`
		Result  []struct {
			EntityID string `json:"entity_id"`
			Platform string `json:"platform"`
			UniqueID string `json:"unique_id"`
		} `json:"result"`
	}
	if err := conn.ReadJSON(&msg); err != nil || msg.Type != "auth_required" {
		return nil, fmt.Errorf("auth_required: %q %v", msg.Type, err)
	}
	if err := conn.WriteJSON(map[string]string{"type": "auth", "access_token": token}); err != nil {
		return nil, err
	}
	if err := conn.ReadJSON(&msg); err != nil || msg.Type != "auth_ok" {
		return nil, fmt.Errorf("auth: %q %s %v", msg.Type, msg.Message, err)
	}
	if err := conn.WriteJSON(map[string]any{"id": 1, "type": "config/entity_registry/list"}); err != nil {
		return nil, err
	}
	if err := conn.ReadJSON(&msg); err != nil || msg.Type != "result" || !msg.Success {
		return nil, fmt.Errorf("entity_registry/list: %q %v", msg.Type, err)
	}

	ids := make(haEntityIDs)
	for _, e := range msg.Result {
		if e.Platform != "mqtt" || e.UniqueID == "" {
			continue
		}
		domain, _, _ := strings.Cut(e.EntityID, ".")
		ids[haEntityKey(domain, e.UniqueID)] = e.EntityID
	}
	return ids, nil
}
