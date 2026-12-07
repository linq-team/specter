// Package web holds the static map page, embedded into the binary.
package web

import "embed"

// FS holds the browser assets served at /.
//
//go:embed *.html *.js *.css *.json all:vendor
var FS embed.FS
