package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// FS holds the compiled offline Web UI assets built by Vite into dist/.
var FS fs.FS

func init() {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic("webui: failed to mount embedded dist filesystem: " + err.Error())
	}
	FS = sub
}
