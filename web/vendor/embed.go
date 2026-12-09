// Package vendor embeds the vendored JavaScript libraries.
package vendor

import "embed"

//go:embed *.js
var FS embed.FS
