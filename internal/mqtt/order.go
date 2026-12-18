package mqtt

import "context"

// camQueueDepth bounds the commands waiting for one camera. A command
// that arrives when the queue is full is dropped and logged, so the
// MQTT callback never blocks.
const camQueueDepth = 32

// runOrdered runs fn after every command queued before it for the same
// camera. Commands for different cameras run in parallel.
func (c *Client) runOrdered(camName string, fn func()) {
	c.queueMu.Lock()
	q, ok := c.camQueues[camName]
	if !ok {
		if c.camQueues == nil {
			c.camQueues = make(map[string]chan func())
		}
		q = make(chan func(), camQueueDepth)
		c.camQueues[camName] = q
		go c.drainQueue(q)
	}
	c.queueMu.Unlock()

	select {
	case q <- fn:
	default:
		c.log.Warn().Str("cam", camName).Msg("MQTT command queue full; command dropped")
	}
}

func (c *Client) drainQueue(q chan func()) {
	ctx := c.rootCtx
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case fn := <-q:
			fn()
		}
	}
}
