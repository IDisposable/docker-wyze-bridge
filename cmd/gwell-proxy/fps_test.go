package main

import "testing"

func TestPublishFPS(t *testing.T) {
	if got := publishFPS("GW_WC_80482C8E1563"); got != 20 {
		t.Errorf("Window Cam fps = %d, want 20", got)
	}
	if got := publishFPS("GW_GC1_80482C8E1563"); got != 15 {
		t.Errorf("OG fps = %d, want 15", got)
	}
}
