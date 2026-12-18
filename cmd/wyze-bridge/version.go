package main

import "runtime/debug"

// resolveVersion returns v when the build stamped it. For a "dev"
// build it appends the short VCS revision, and ".dirty" for a
// modified tree.
func resolveVersion(v string) string {
	if v != "dev" {
		return v
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return v
	}
	return devVersion(v, info.Settings)
}

func devVersion(v string, settings []debug.BuildSetting) string {
	var rev string
	var dirty bool
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return v
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	v += "-" + rev
	if dirty {
		v += ".dirty"
	}
	return v
}
