// Package version reports the version of the running build.
package version

import "runtime/debug"

// release is the version a release build is stamped with:
//
//	go build -o bin/ -ldflags "-X github.com/grauzone-labs/prompt-jail/internal/version.release=v1.2.3" ./cmd/...
var release string

// String returns the version of this build: the stamped release version, or
// else the version the Go toolchain took from the Git commit of the build,
// or else "dev".
func String() string {
	if release != "" {
		return release
	}
	// The toolchain records "(devel)" when it has no Git commit to take a
	// version from: in a build without Git information, or with "go run".
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}
