package theme

import (
	"fmt"
	"html/template"
	"net/url"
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
			return "/static/" + path.Clean(p) + "?v=" + url.QueryEscape(e.assetVersion), nil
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
