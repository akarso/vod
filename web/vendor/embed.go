// Package vendor embeds the vendored JavaScript libraries (and their CSS).
package vendor

import "embed"

//go:embed *.js *.css
var FS embed.FS
