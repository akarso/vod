// Package i18n holds UI translations loaded from locales/*.yaml files.
package i18n

import (
	"fmt"
	"io/fs"
	"path"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Bundle maps locale -> dotted key -> text.
type Bundle struct {
	def  string
	msgs map[string]map[string]string
}

// Load reads locales/*.yaml from every layer. Later layers override earlier ones
// key by key, so an installation theme only needs the keys it changes.
func Load(defaultLocale string, layers []fs.FS) (*Bundle, error) {
	b := &Bundle{def: defaultLocale, msgs: map[string]map[string]string{}}
	for _, layer := range layers {
		files, err := fs.Glob(layer, "locales/*.yaml")
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			raw, err := fs.ReadFile(layer, f)
			if err != nil {
				return nil, fmt.Errorf("i18n: read %s: %w", f, err)
			}
			var tree map[string]any
			if err := yaml.Unmarshal(raw, &tree); err != nil {
				return nil, fmt.Errorf("i18n: parse %s: %w", f, err)
			}
			loc := strings.TrimSuffix(path.Base(f), ".yaml")
			if b.msgs[loc] == nil {
				b.msgs[loc] = map[string]string{}
			}
			flatten(b.msgs[loc], "", tree)
		}
	}
	return b, nil
}

func flatten(dst map[string]string, prefix string, tree map[string]any) {
	for k, v := range tree {
		key := prefix + k
		if sub, ok := v.(map[string]any); ok {
			flatten(dst, key+".", sub)
			continue
		}
		dst[key] = fmt.Sprint(v)
	}
}

// Default returns the default locale.
func (b *Bundle) Default() string { return b.def }

// T returns the text for key: requested locale, then default locale, then the key itself.
func (b *Bundle) T(locale, key string) string {
	if s, ok := b.msgs[locale][key]; ok {
		return s
	}
	if s, ok := b.msgs[b.def][key]; ok {
		return s
	}
	return key
}
