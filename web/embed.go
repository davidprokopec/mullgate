// Package web holds the dashboard assets embedded into the mullgate binary.
package web

import "embed"

// Files contains the dashboard under static/.
//
//go:embed static
var Files embed.FS
