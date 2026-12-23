// Package web holds the browser interface, built into the program.
package web

import "embed"

//go:embed index.html style.css icon.svg icon-cookie.svg manifest.json js i18n
var Files embed.FS
