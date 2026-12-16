package webui

import "embed"

// FS holds the offline embedded Web UI assets for the LAN Deploy control panel.
//
//go:embed index.html style.css app.js
var FS embed.FS
