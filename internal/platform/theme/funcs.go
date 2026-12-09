package theme

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
)

// funcs are the template functions of contract 1: t, asset, url.
func (e *Engine) funcs(locale string) template.FuncMap {
	return template.FuncMap{
		"t": func(key string) string { return e.bundle.T(locale, key) },
		"asset": func(p string) (string, error) {
			if !fs.ValidPath(p) || p == "." {
				return "", fmt.Errorf("asset: invalid path %q", p)
			}
			if !e.live {
				if h, ok := e.hashes.Load(p); ok {
					return assetURL(p, h.(string)), nil
				}
			}
			b, err := fs.ReadFile(e.static, p)
			if err != nil {
				return "", fmt.Errorf("asset: %w", err)
			}
			sum := sha256.Sum256(b)
			h := hex.EncodeToString(sum[:])[:10]
			e.hashes.Store(p, h)
			return assetURL(p, h), nil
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

func assetURL(p, hash string) string { return "/static/" + p + "?v=" + hash }
