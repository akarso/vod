// Package version exposes the build version (set via -ldflags).
package version

// Version is overridden at build time: -ldflags "-X github.com/akarso/vod/internal/platform/version.Version=1.2.3".
var Version = "dev"

func String() string { return "vod " + Version }
