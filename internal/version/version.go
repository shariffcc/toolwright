// Package version holds build metadata. The variables are set at build time
// by the linker, e.g. `go build -ldflags "-X .../internal/version.Version=0.1.0"`
// (see Makefile and .goreleaser.yaml).
package version

import (
	"runtime"
	"runtime/debug"
)

// Set via -ldflags. They must be plain string variables (not constants) for
// the linker's -X flag to overwrite them.
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// Info is the structured form used by `tw version --json`.
type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	Date      string `json:"date"`
	GoVersion string `json:"go_version"`
	Platform  string `json:"platform"`
}

// Get returns the build info. When built with `go install ...@v0.1.0` there
// are no ldflags, so we fall back to the module version Go embeds in the binary.
func Get() Info {
	v := Version
	if v == "dev" {
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			v = bi.Main.Version
		}
	}
	return Info{
		Version:   v,
		Commit:    Commit,
		Date:      Date,
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
	}
}

// Short returns just the version string, used in the JSON envelope.
func Short() string { return Get().Version }
