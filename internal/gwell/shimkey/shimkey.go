// Package shimkey names the key that gwell-proxy shows to the bridge.
package shimkey

// gwell-proxy sends the key from Env in Header when it asks the bridge for a
// camera or a token. The bridge makes a new key at each start. It is not a
// flag, because the bridge logs the flags.
const (
	Env    = "GWELL_SHIM_KEY"
	Header = "X-Gwell-Shim-Key"
)
