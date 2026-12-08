package main

import "runtime/debug"

// install.sh sets version from git describe. Plain go builds and go install
// carry their own module or VCS metadata in the executable.
var version string

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if v := info.Main.Version; v != "" && v != "(devel)" {
			return v
		}
		// Go 1.23 records the revision but no module version for local builds.
		var revision, suffix string
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				if setting.Value == "true" {
					suffix = "-dirty"
				}
			}
		}
		if revision != "" {
			return revision + suffix
		}
	}
	return "devel"
}
