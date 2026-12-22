package config

import "testing"

func TestSetLegacyVars(t *testing.T) {
	env := map[string]string{
		"WB_AUTH":         "true",
		"SNAPSHOT_FORMAT": "",
		"BRIDGE_IP":       "192.168.1.5",
	}
	got := setLegacyVars(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})

	want := []LegacyVar{{"WB_AUTH", "BRIDGE_AUTH"}, {"SNAPSHOT_FORMAT", ""}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}
