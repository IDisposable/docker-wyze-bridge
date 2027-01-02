package mqtt

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"

	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
)

const (
	// ackTimeout is the wait for the broker to confirm one message.
	ackTimeout = 5 * time.Second
	// retainedWait is the time for the retained discovery messages to come
	// after the subscription.
	retainedWait = 2 * time.Second
	// unloadWait is the time for Home Assistant to unload the entities. It
	// refuses a new one while an entity with the same unique_id is there.
	unloadWait = 3 * time.Second
)

// migrateDiscovery moves the entities from one discovery message each, as
// bridge 5.14 and older sent them, to one message for each device. Home
// Assistant then keeps the entity IDs, the history and the user's changes.
// It looks at the broker for the old messages, so it does nothing when there
// are none.
func (c *Client) migrateDiscovery() {
	c.migrateMu.Lock()
	defer c.migrateMu.Unlock()
	if !c.holdDiscovery.Load() {
		c.PublishAllDiscovery()
		return
	}
	old := c.findOldDiscovery()
	if len(old) > 0 {
		c.log.Info().Int("entities", len(old)).Msg("moving the Home Assistant entities to device discovery")
		for _, topic := range old {
			// Not retained: after a stop here the old messages are still there,
			// and the next start does this again.
			c.publishAndWait(topic, `{"migrate_discovery": true}`, false)
		}
		c.sleep(unloadWait)
	}
	if !c.IsConnected() {
		return // the next connect starts again
	}
	c.holdDiscovery.Store(false)
	c.PublishAllDiscovery()
	for _, topic := range old {
		c.publishAndWait(topic, "", true)
	}
}

// findOldDiscovery lists the topics of the retained single-entity discovery
// messages of this bridge.
func (c *Client) findOldDiscovery() []string {
	if c.oldDiscovery != nil {
		return c.oldDiscovery()
	}
	var mu sync.Mutex
	var found []string
	pattern := c.dtopic + "/+/+/config"
	token := c.paho.Subscribe(pattern, 1, func(_ paho.Client, msg paho.Message) {
		defer safe.Recover("mqtt old discovery")
		if msg.Retained() && c.isOldDiscovery(msg.Topic(), msg.Payload()) {
			mu.Lock()
			found = append(found, msg.Topic())
			mu.Unlock()
		}
	})
	if !token.WaitTimeout(ackTimeout) || token.Error() != nil {
		c.log.Warn().Err(token.Error()).Str("topic", pattern).
			Msg("cannot read the discovery topics, so old Home Assistant entities of this bridge stay; the MQTT user needs read access to them")
		return nil
	}
	c.sleep(retainedWait)
	c.paho.Unsubscribe(pattern).WaitTimeout(ackTimeout)
	mu.Lock()
	defer mu.Unlock()
	return found
}

// isOldDiscovery says whether a discovery message is from an older version of
// this bridge: it is for one entity, and its topics are below c.topic. Another
// bridge at the same broker has another MQTT_TOPIC.
func (c *Client) isOldDiscovery(topic string, payload []byte) bool {
	if strings.HasPrefix(topic, c.dtopic+"/device/") {
		return false
	}
	var cfg struct {
		UniqueID string `json:"unique_id"`
		State    string `json:"state_topic"`
		Command  string `json:"command_topic"`
		Topic    string `json:"topic"`
	}
	if json.Unmarshal(payload, &cfg) != nil || !strings.HasPrefix(cfg.UniqueID, "wyze_") {
		return false
	}
	for _, t := range []string{cfg.State, cfg.Command, cfg.Topic} {
		if strings.HasPrefix(t, c.topic+"/") {
			return true
		}
	}
	return false
}

// publishAndWait publishes a message and waits for the broker, so that a long
// list of them does not fill the publish queue.
func (c *Client) publishAndWait(topic, payload string, retained bool) {
	if c.publishHook != nil {
		c.publishHook(topic, payload, retained)
		return
	}
	token := c.paho.Publish(topic, 1, retained, payload)
	if !token.WaitTimeout(ackTimeout) || token.Error() != nil {
		c.log.Warn().Err(token.Error()).Str("topic", topic).Msg("MQTT publish failed")
	}
}

func (c *Client) sleep(d time.Duration) {
	if c.publishHook != nil {
		return
	}
	select {
	case <-c.ctx().Done():
	case <-time.After(d):
	}
}

// birthDelay is the longest wait before the discovery messages go out again
// after Home Assistant starts. Each program at the broker waits for a random
// time, so that they do not all send at once.
const birthDelay = 10 * time.Second

// handleBirth sends the discovery messages again when Home Assistant starts.
func (c *Client) handleBirth(_ paho.Client, msg paho.Message) {
	if msg.Retained() || strings.ToLower(strings.TrimSpace(string(msg.Payload()))) != "online" {
		return
	}
	c.log.Info().Msg("Home Assistant started; sending the discovery messages again")
	safe.Go("mqtt birth", func() {
		c.sleep(rand.N(birthDelay))
		if c.ctx().Err() == nil && c.IsConnected() {
			c.announce()
		}
	})
}

// announce publishes the states and the discovery messages of all cameras.
func (c *Client) announce() {
	for _, cam := range c.camMgr.Cameras() {
		c.PublishCameraState(cam)
		c.PublishCameraInfo(cam)
	}
	c.PublishAllDiscovery()
}
