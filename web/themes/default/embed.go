// Package defaulttheme embeds the base storefront theme used as fallback.
package defaulttheme

import "embed"

//go:embed theme.yaml emails layouts pages partials locales static
var FS embed.FS
