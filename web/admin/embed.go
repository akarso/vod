// Package admin embeds the admin panel's templates, texts and static files.
package admin

import "embed"

//go:embed layouts pages locales static
var FS embed.FS
