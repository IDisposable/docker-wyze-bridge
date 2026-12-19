package main

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersionKeepsStamped(t *testing.T) {
	if got := resolveVersion("9.9.9-test"); got != "9.9.9-test" {
		t.Errorf("resolveVersion = %q, want the stamped value", got)
	}
}

func TestDevVersion(t *testing.T) {
	rev := debug.BuildSetting{Key: "vcs.revision", Value: "0123456789abcdef"}
	tests := []struct {
		name     string
		settings []debug.BuildSetting
		want     string
	}{
		{"no vcs", nil, "dev"},
		{"clean", []debug.BuildSetting{rev, {Key: "vcs.modified", Value: "false"}}, "dev-0123456"},
		{"dirty", []debug.BuildSetting{rev, {Key: "vcs.modified", Value: "true"}}, "dev-0123456.dirty"},
		{"short rev", []debug.BuildSetting{{Key: "vcs.revision", Value: "abc"}}, "dev-abc"},
	}
	for _, tt := range tests {
		if got := devVersion("dev", tt.settings); got != tt.want {
			t.Errorf("%s: devVersion = %q, want %q", tt.name, got, tt.want)
		}
	}
}
