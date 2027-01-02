package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/IDisposable/docker-wyze-bridge/internal/gwell/shimkey"
)

func TestShimClientSendsKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(shimkey.Header) != "k1" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`["AA"]`))
	}))
	defer srv.Close()
	ids, err := newWyzeShimClient(srv.URL, "k1").GetCameraList()
	if err != nil || !slices.Equal(ids, []string{"AA"}) {
		t.Errorf("list = %q, %v", ids, err)
	}
	if _, err := newWyzeShimClient(srv.URL, "").GetCameraList(); err == nil {
		t.Error("no error without the key")
	}
}
