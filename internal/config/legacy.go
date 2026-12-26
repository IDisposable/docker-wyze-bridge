package config

import "os"

// LegacyVar is an environment variable name from before 4.0 that the
// bridge no longer reads.
type LegacyVar struct {
	Old string
	New string // empty when the setting was removed
}

var legacyVars = []LegacyVar{
	{"TOTP_KEY", "WYZE_TOTP_KEY"},
	{"WB_IP", "BRIDGE_IP"},
	{"WB_PORT", "BRIDGE_PORT"},
	{"WB_AUTH", "BRIDGE_AUTH"},
	{"WB_USERNAME", "BRIDGE_USERNAME"},
	{"WB_PASSWORD", "BRIDGE_PASSWORD"},
	{"WB_API", "BRIDGE_API_TOKEN"},
	{"IMG_DIR", "SNAPSHOT_PATH"},
	{"SNAPSHOT_INT", "SNAPSHOT_INTERVAL"},
	{"SNAPSHOT_FORMAT", ""},
	{"MQTT_DTOPIC", "MQTT_DISCOVERY_TOPIC"},
	{"ROTATE_DOOR", ""},
}

// SetLegacyVars returns the old variable names that are set in the
// environment.
func SetLegacyVars() []LegacyVar {
	return setLegacyVars(os.LookupEnv)
}

func setLegacyVars(lookup func(string) (string, bool)) []LegacyVar {
	var found []LegacyVar
	for _, v := range legacyVars {
		if _, ok := lookup(v.Old); ok {
			found = append(found, v)
		}
	}
	return found
}
