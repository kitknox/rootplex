package wire

import (
	"runtime"
	"runtime/debug"
)

// Set by the linker when the build date or release version is known.
var (
	builtAt        string
	releaseVersion = Version
)

// ReleaseVersion returns the build's version string, defaulting to Version.
func ReleaseVersion() string {
	if releaseVersion != "" {
		return releaseVersion
	}
	return Version
}

// VersionInfo returns build metadata for the control protocol and CLI.
// An archive built outside Git may have no revision information.
func VersionInfo() map[string]any {
	info := map[string]any{"rex_version": ReleaseVersion(), "api_revision": Revision, "platform": runtime.GOOS + "_" + runtime.GOARCH, "dirty": false}
	if builtAt != "" {
		info["built_at"] = builtAt
	}
	if build, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range build.Settings {
			switch setting.Key {
			case "vcs.revision":
				info["commit"] = setting.Value
			case "vcs.modified":
				info["dirty"] = setting.Value == "true"
			}
		}
	}
	return info
}
