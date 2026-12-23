//go:build ui

// Package web exposes the built SPA. Build with -tags ui after the UI build
// has produced web/dist; without the tag the binary is API-only.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// FS returns the UI root, or nil when this build has no UI.
func FS() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil
	}
	return sub
}
