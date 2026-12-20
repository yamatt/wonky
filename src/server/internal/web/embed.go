// Package web embeds the compiled Svelte single-page app, so the whole service
// ships as one static binary.
package web

import (
	"embed"
	"io/fs"
)

// dist holds the Vite build output. It is produced by `npm run build` in ui/,
// which writes here; only .gitkeep is committed.
//
//go:embed all:dist
var dist embed.FS

// FS returns the SPA files rooted at the build directory.
func FS() (fs.FS, error) {
	return fs.Sub(dist, "dist")
}

// Built reports whether a real SPA build is embedded, rather than just the
// placeholder that keeps the embed directive compiling.
func Built() bool {
	sub, err := FS()
	if err != nil {
		return false
	}
	_, err = fs.Stat(sub, "index.html")
	return err == nil
}
