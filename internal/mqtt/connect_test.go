package mqtt

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestConnectRetriesUntilBrokerAnswers(t *testing.T) {
	c := NewClient(context.Background(), Config{}, nil, nil, "", zerolog.Nop())
	c.retryEvery = time.Millisecond
	var attempts atomic.Int32
	connected := make(chan struct{})
	c.dial = func() error {
		if attempts.Add(1) < 3 {
			return errors.New("connection refused")
		}
		close(connected)
		return nil
	}

	if err := c.Connect(); err == nil {
		t.Fatal("Connect = nil, want the first attempt's error")
	}
	select {
	case <-connected:
	case <-time.After(2 * time.Second):
		t.Fatalf("no connect after %d attempts", attempts.Load())
	}
	time.Sleep(20 * time.Millisecond)
	if n := attempts.Load(); n != 3 {
		t.Errorf("attempts = %d, want 3 (no retry after a connect)", n)
	}
}

func TestConnectRetryStopsOnShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := NewClient(ctx, Config{}, nil, nil, "", zerolog.Nop())
	c.retryEvery = time.Millisecond
	var attempts atomic.Int32
	c.dial = func() error {
		attempts.Add(1)
		return errors.New("connection refused")
	}

	_ = c.Connect()
	time.Sleep(20 * time.Millisecond)
	cancel()
	time.Sleep(20 * time.Millisecond)
	stopped := attempts.Load()
	time.Sleep(50 * time.Millisecond)
	if n := attempts.Load(); n != stopped {
		t.Errorf("attempts went from %d to %d after shutdown", stopped, n)
	}
}

func TestConnectNoRetryOnSuccess(t *testing.T) {
	c := NewClient(context.Background(), Config{}, nil, nil, "", zerolog.Nop())
	c.retryEvery = time.Millisecond
	var attempts atomic.Int32
	c.dial = func() error {
		attempts.Add(1)
		return nil
	}

	if err := c.Connect(); err != nil {
		t.Fatalf("Connect = %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if n := attempts.Load(); n != 1 {
		t.Errorf("attempts = %d, want 1", n)
	}
}
