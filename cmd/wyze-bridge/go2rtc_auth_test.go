package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestWarnGo2RTCAPIAuth(t *testing.T) {
	cases := []struct {
		name, user, pass string
		wantLevel        string // the one warn-or-louder line expected, "" for none
	}{
		{"neither set", "", "", "warn"},
		{"username only", "admin", "", "error"},
		{"password only", "", "secret", "error"},
		{"both set", "admin", "secret", ""},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		warnGo2RTCAPIAuth(zerolog.New(&buf), c.user, c.pass)
		var loud []map[string]string
		for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			if line == "" {
				continue
			}
			var ev map[string]string
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				t.Fatalf("%s: bad log line %q", c.name, line)
			}
			if ev["level"] == "warn" || ev["level"] == "error" {
				loud = append(loud, ev)
			}
		}
		if c.wantLevel == "" {
			if len(loud) != 0 {
				t.Errorf("%s: got %v, want no warnings", c.name, loud)
			}
			continue
		}
		if len(loud) != 1 || loud[0]["level"] != c.wantLevel {
			t.Fatalf("%s: got %v, want exactly one %s line", c.name, loud, c.wantLevel)
		}
		msg := loud[0]["message"]
		for _, want := range []string{"1984", "GO2RTC_API_USERNAME", "GO2RTC_API_PASSWORD"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: message %q lacks %q", c.name, msg, want)
			}
		}
		if c.wantLevel == "error" && !strings.Contains(msg, "OFF") {
			t.Errorf("%s: message %q doesn't say sign-in stays off", c.name, msg)
		}
	}
}
