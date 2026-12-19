package webui

import (
	"context"
	"strings"
	"time"

	"github.com/IDisposable/docker-wyze-bridge/internal/hacore"
)

// haEntityIDs maps "<domain>\x00<unique_id>" to the entity ID HA
// registered, for the bridge's MQTT entities and the generic cameras.
type haEntityIDs map[string]string

func haEntityKey(domain, uniqueID string) string { return domain + "\x00" + uniqueID }

// fetchEntityIDs reads HA's entity registry. The add-on needs
// homeassistant_api.
func fetchEntityIDs(ctx context.Context, client *hacore.Client) (haEntityIDs, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s, err := client.Open(ctx)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	reg, err := s.EntityRegistry(ctx)
	if err != nil {
		return nil, err
	}
	ids := make(haEntityIDs)
	for _, e := range reg {
		if (e.Platform != "mqtt" && e.Platform != "generic") || e.UniqueID == "" {
			continue
		}
		domain, _, _ := strings.Cut(e.EntityID, ".")
		ids[haEntityKey(domain, e.UniqueID)] = e.EntityID
	}
	return ids, nil
}
