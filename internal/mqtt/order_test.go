package mqtt

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestRunOrdered_KeepsArrivalOrderPerCamera(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Client{rootCtx: ctx, log: zerolog.Nop()}

	var mu sync.Mutex
	var got []int
	done := make(chan struct{})
	for i := range 20 {
		c.runOrdered("cam", func() {
			// The first command is the slowest; later ones must still wait.
			if i == 0 {
				time.Sleep(20 * time.Millisecond)
			}
			mu.Lock()
			got = append(got, i)
			n := len(got)
			mu.Unlock()
			if n == 20 {
				close(done)
			}
		})
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("queue did not drain")
	}
	for i, v := range got {
		if v != i {
			t.Fatalf("order = %v", got)
		}
	}
}
