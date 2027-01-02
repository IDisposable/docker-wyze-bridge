// Package mqtt handles MQTT publishing, subscription, and Home Assistant discovery.
package mqtt

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/rs/zerolog"

	"github.com/IDisposable/docker-wyze-bridge/internal/camcmd"
	"github.com/IDisposable/docker-wyze-bridge/internal/camera"
	"github.com/IDisposable/docker-wyze-bridge/internal/safe"
	"github.com/IDisposable/docker-wyze-bridge/internal/wyzeapi"
)

// maxInflightPublishes caps concurrent publish-token waiter goroutines.
// publish() drops the message when saturated.
const maxInflightPublishes = 1024

// Client manages the MQTT broker connection and message handling.
// rootCtx (set via SetRootContext) ties subscribe-handler goroutines
// to the bridge's shutdown so fire-and-forget work cancels cleanly.
// publishSem bounds concurrent publish-waiter goroutines.
type Client struct {
	log     zerolog.Logger
	paho    paho.Client
	topic   string // MQTT_TOPIC, default "wyzebridge"
	dtopic  string // MQTT_DISCOVERY_TOPIC, default "homeassistant"
	camMgr  *camera.Manager
	wyzeAPI camcmd.Cloud
	ctl     cameraControl
	cmd     *camcmd.Sender
	gwell   camcmd.Gwell
	lake    lakeControl
	// reader reads settings from a live session; wokenReader also dials
	// a camera with no viewer. polling holds the cameras with a poll
	// read waiting (readback.go).
	reader       paramReader
	wokenReader  paramReader
	polling      sync.Map
	irRange      sync.Map // names of the cameras that reported far and near IR LEDs
	nightTrigger sync.Map // names of the cameras that reported night_trigger
	card         sync.Map // names of the cameras that reported a microSD card
	cardUsed     sync.Map // names of the cameras that reported the used space of the card
	cloudSets    sync.Map // camera name to the time of the last set (cloudstate.go)
	publishHook  func(topic, payload string, retained bool)
	sirenEnabled bool
	garageDoor   bool // set/garage_door is allowed
	bridgeIP     string
	rtspPort     int
	apiPort      int
	substream    func(cam string) bool
	rootCtx      context.Context
	publishSem   chan struct{}
	droppedPubs  atomic.Uint64
	onSnapshot   func(ctx context.Context, camName string)         // snapshot trigger callback
	onRecord     func(ctx context.Context, camName, action string) // record start/stop callback (action = "start"|"stop")
	onDiscover   func(ctx context.Context)                         // bridge-wide rediscovery trigger
	mu           sync.Mutex
	connected    bool
	// dial makes one broker connect attempt. retryEvery is the wait
	// between attempts until the first connect succeeds.
	dial       func() error
	retryEvery time.Duration
	// camQueues holds one ordered command queue per camera (order.go).
	queueMu   sync.Mutex
	camQueues map[string]chan func()
	// events is false when the bridge does not read the Wyze events. detected
	// holds when each detection sensor that is on turns off, by topic.
	events     bool
	detectedMu sync.Mutex
	detected   map[string]time.Time
	// holdDiscovery keeps the discovery messages back until migrateDiscovery
	// took the old ones away. oldDiscovery replaces the look at the broker in
	// a test.
	holdDiscovery atomic.Bool
	migrateMu     sync.Mutex
	oldDiscovery  func() []string
	// status feeds the bridge/version and sidecar topics (bridge_status.go).
	status bridgeStatus
}

// Config holds MQTT connection settings.
type Config struct {
	Host           string
	Port           int
	Username       string
	Password       string
	Topic          string
	DiscoveryTopic string
	// RTSPPort and APIPort are go2rtc's listeners, for the stream URLs.
	RTSPPort int
	APIPort  int
	// Version is the bridge version, for bridge/version and the HA device.
	Version string
	// Substream says whether a camera has a <cam>_sub stream, for
	// rtsp_sub_url in stream_info. nil is none.
	Substream func(cam string) bool
	// Events says that PublishDetection gets the events of the cameras.
	Events bool
}

// NewClient creates a new MQTT client. ctx is the bridge's
// signal-cancellable root context; subscribe-handler fire-and-forget
// goroutines derive from it so they cancel on shutdown.
func NewClient(ctx context.Context, cfg Config, camMgr *camera.Manager, api *wyzeapi.Client, bridgeIP string, log zerolog.Logger) *Client {
	var cloudAPI camcmd.Cloud
	if api != nil {
		cloudAPI = api
	}
	c := &Client{
		log:        log,
		topic:      cfg.Topic,
		dtopic:     cfg.DiscoveryTopic,
		camMgr:     camMgr,
		wyzeAPI:    cloudAPI,
		bridgeIP:   bridgeIP,
		rtspPort:   cfg.RTSPPort,
		apiPort:    cfg.APIPort,
		substream:  cfg.Substream,
		events:     cfg.Events,
		rootCtx:    ctx,
		publishSem: make(chan struct{}, maxInflightPublishes),
		retryEvery: connectRetryEvery,
		status:     bridgeStatus{version: cfg.Version},
	}
	c.dial = c.connectOnce
	c.holdDiscovery.Store(true)

	opts := paho.NewClientOptions()
	opts.AddBroker(fmt.Sprintf("tcp://%s:%d", cfg.Host, cfg.Port))
	opts.SetClientID("wyze-bridge")
	opts.SetAutoReconnect(true)
	opts.SetMaxReconnectInterval(30 * time.Second)
	opts.SetKeepAlive(60 * time.Second)
	opts.SetCleanSession(false)

	if cfg.Username != "" {
		opts.SetUsername(cfg.Username)
	}
	if cfg.Password != "" {
		opts.SetPassword(cfg.Password)
	}

	// LWT: bridge offline on disconnect
	opts.SetWill(
		fmt.Sprintf("%s/bridge/state", c.topic),
		"offline",
		1,    // QoS 1
		true, // retain
	)

	opts.SetOnConnectHandler(func(_ paho.Client) {
		defer safe.Recover("mqtt on connect")
		c.mu.Lock()
		c.connected = true
		c.mu.Unlock()
		c.log.Info().Msg("MQTT connected")
		c.onConnect()
	})

	opts.SetConnectionLostHandler(func(_ paho.Client, err error) {
		defer safe.Recover("mqtt connection lost")
		c.mu.Lock()
		c.connected = false
		c.mu.Unlock()
		c.log.Warn().Err(err).Msg("MQTT connection lost")
	})

	c.paho = paho.NewClient(opts)
	return c
}

// connectRetryEvery is the wait between first-connect attempts.
const connectRetryEvery = 15 * time.Second

// Connect connects to the broker. When the first attempt fails, it
// returns that error and keeps trying in the background until a
// connect succeeds or the root context ends. paho's auto-reconnect
// covers drops after that. onConnect publishes state and discovery on
// the attempt that succeeds.
func (c *Client) Connect() error {
	err := c.dial()
	if err != nil {
		go safe.Loop(c.rootCtx, "mqtt connect retry", func(context.Context) { c.retryConnect(err) })
	}
	return err
}

func (c *Client) connectOnce() error {
	token := c.paho.Connect()
	token.Wait()
	if err := token.Error(); err != nil {
		return fmt.Errorf("mqtt connect: %w", err)
	}
	return nil
}

// retryConnect logs a new error at once and a repeated one on retry
// 1, 2, 4, 8 and so on.
func (c *Client) retryConnect(last error) {
	t := time.NewTicker(c.retryEvery)
	defer t.Stop()
	for n := uint64(1); ; n++ {
		select {
		case <-c.rootCtx.Done():
			return
		case <-t.C:
		}
		err := c.dial()
		if err == nil {
			c.log.Info().Uint64("attempts", n+1).Msg("MQTT connected after retry")
			return
		}
		if err.Error() != last.Error() || n&(n-1) == 0 {
			c.log.Warn().Err(err).Uint64("attempt", n+1).Dur("retry_in", c.retryEvery).Msg("MQTT connect failed")
		}
		last = err
	}
}

// Disconnect gracefully disconnects from the MQTT broker. The broker does not
// send the will after a clean disconnect, so this waits for the offline state.
func (c *Client) Disconnect() {
	if c.IsConnected() {
		c.publishAndWait(c.topic+"/bridge/state", "offline", true)
	}
	c.paho.Disconnect(1000)
}

// OnSnapshotRequest registers a callback for MQTT-triggered snapshots.
func (c *Client) OnSnapshotRequest(fn func(ctx context.Context, camName string)) {
	c.onSnapshot = fn
}

// OnRecordRequest registers a callback for MQTT-triggered record
// start/stop. action is "start" or "stop".
func (c *Client) OnRecordRequest(fn func(ctx context.Context, camName, action string)) {
	c.onRecord = fn
}

// OnDiscoverRequest registers a callback for MQTT-triggered bridge
// rediscovery (re-poll Wyze API for added/removed cameras).
func (c *Client) OnDiscoverRequest(fn func(ctx context.Context)) {
	c.onDiscover = fn
}

// IsConnected returns whether the client is currently connected.
func (c *Client) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

// onConnect is called on initial connect and reconnect.
func (c *Client) onConnect() {
	// Publish bridge online
	c.publish(fmt.Sprintf("%s/bridge/state", c.topic), "online", true)

	// Re-subscribe to command topics
	c.subscribeCommands()

	// Re-publish all camera states
	for _, cam := range c.camMgr.Cameras() {
		c.PublishCameraState(cam)
		c.PublishCameraInfo(cam)
	}

	c.PublishBridgeStatus()
	c.migrateDiscovery()
}

func (c *Client) publish(topic, payload string, retained bool) {
	if c.publishHook != nil {
		c.publishHook(topic, payload, retained)
		return
	}
	c.publishGuarded(topic, payload, retained)
}

func (c *Client) publishBytes(topic string, payload []byte, retained bool) {
	if c.publishHook != nil {
		c.publishHook(topic, string(payload), retained)
		return
	}
	c.publishGuarded(topic, payload, retained)
}

// publishGuarded acquires a publishSem slot or drops the message.
// Drops are counted; logs fire on count == 1 and at every power of
// two thereafter (loud-then-rate-limited).
func (c *Client) publishGuarded(topic string, payload any, retained bool) {
	select {
	case c.publishSem <- struct{}{}:
	default:
		n := c.droppedPubs.Add(1)
		if n == 1 || (n&(n-1)) == 0 {
			c.log.Warn().Uint64("dropped_total", n).Str("topic", topic).Msg("MQTT publish saturated; dropping message")
		}
		return
	}
	token := c.paho.Publish(topic, 1, retained, payload)
	safe.Go(safe.Name{"mqtt publish", topic}, func() {
		defer func() { <-c.publishSem }()
		token.Wait()
		if err := token.Error(); err != nil {
			c.log.Warn().Err(err).Str("topic", topic).Msg("MQTT publish failed")
		}
	})
}

func (c *Client) subscribe(topic string, handler paho.MessageHandler) {
	token := c.paho.Subscribe(topic, 1, func(cl paho.Client, msg paho.Message) {
		defer safe.Recover(safe.Name{"mqtt handler", msg.Topic()})
		handler(cl, msg)
	})
	safe.Go(safe.Name{"mqtt subscribe", topic}, func() {
		token.Wait()
		if err := token.Error(); err != nil {
			c.log.Warn().Err(err).Str("topic", topic).Msg("MQTT subscribe failed")
		}
	})
}
