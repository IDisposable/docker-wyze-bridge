package main

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// blockingRT never answers: it returns only when the request's context
// ends. No socket is opened.
type blockingRT struct{ sawCancel chan struct{} }

func (rt blockingRT) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	close(rt.sawCancel)
	return nil, req.Context().Err()
}

// The control session's token fetch must end with the request's ctx,
// not up to ctlTokenTimeout later.
func TestShimTokenBoundedByRequestCtx(t *testing.T) {
	rt := blockingRT{sawCancel: make(chan struct{})}
	client := &wyzeShimClient{baseURL: "http://shim.invalid", httpClient: &http.Client{Transport: rt}}
	get := shimToken(client)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_ = get(ctx, "cam") // falls back to the shared token (nil here)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("token fetch outlived the request ctx by %v", d-50*time.Millisecond)
	}
	select {
	case <-rt.sawCancel:
	default:
		t.Fatal("the HTTP request was not bound to the request ctx")
	}
}

func TestShimTokenNilHTTPClient(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // no fetch is attempted on a done ctx
	_ = shimToken(&wyzeShimClient{baseURL: "http://shim.invalid"})(ctx, "cam")
}
