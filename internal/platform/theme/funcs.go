package theme

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"path"
	"strings"
)

// funcs are the template functions of contract 1: t, asset, url.
func (e *Engine) funcs(locale string) template.FuncMap {
	return template.FuncMap{
		"t": func(key string) string { return e.bundle.T(locale, key) },
		"asset": func(p string) (string, error) {
			if strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
				return "", fmt.Errorf("asset: invalid path %q", p)
			}
			clean := path.Clean(p)
			b, err := fs.ReadFile(e.static, clean)
			if err != nil {
				return "", fmt.Errorf("asset: %w", err)
			}
			sum := sha256.Sum256(b)
			return "/static/" + clean + "?v=" + hex.EncodeToString(sum[:])[:10], nil
		},
		"url": func(name string) (string, error) {
			switch name {
			case "home":
				return e.HomePath(locale), nil
			}
			return "", fmt.Errorf("url: unknown route %q", name)
		},
	}
}
