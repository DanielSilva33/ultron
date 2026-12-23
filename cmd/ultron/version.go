package main

import (
	"fmt"
	"runtime/debug"
	"sync"
)

// Set by the linker: `ultron install` and the Dockerfile. A plain `go
// build` in a checkout falls back to the commit Go stamps.
var version, buildTime, dirty = "dev", "", ""

type buildID struct{ Version, Dirty, Built string }

var build = sync.OnceValue(func() buildID {
	info, _ := debug.ReadBuildInfo()
	return buildFrom(version, dirty, buildTime, info)
})

func buildFrom(version, dirty, built string, info *debug.BuildInfo) buildID {
	b := buildID{Version: version, Dirty: or(dirty, "unknown"), Built: or(built, "unknown")}
	if version != "dev" || info == nil {
		return b
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			b.Version = s.Value
		case "vcs.modified":
			b.Dirty = s.Value
		}
	}
	return b
}

// String is what `ultron version` prints; install.Checker reads it.
func (b buildID) String() string {
	return fmt.Sprintf("%s dirty=%s built=%s", b.Version, b.Dirty, b.Built)
}
