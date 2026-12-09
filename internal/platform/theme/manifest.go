// Package theme renders the storefront from an overlay of an installation theme on the embedded default.
package theme

import (
	"errors"
	"fmt"
	"io/fs"

	"go.yaml.in/yaml/v3"
)

// ContractVersion is the theme contract (view-model + file layout) this binary implements.
const ContractVersion = 1

// Manifest is theme.yaml.
type Manifest struct {
	Name     string   `yaml:"name"`
	Version  string   `yaml:"version"`
	Contract int      `yaml:"contract"`
	Extends  string   `yaml:"extends"`
	Locales  []string `yaml:"locales"`
}

// LoadManifest reads and validates theme.yaml from the theme root.
func LoadManifest(fsys fs.FS) (Manifest, error) {
	raw, err := fs.ReadFile(fsys, "theme.yaml")
	if err != nil {
		return Manifest{}, fmt.Errorf("theme: read theme.yaml: %w", err)
	}
	var m Manifest
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return Manifest{}, fmt.Errorf("theme: parse theme.yaml: %w", err)
	}
	if m.Name == "" {
		return Manifest{}, errors.New("theme: theme.yaml: name is required")
	}
	if len(m.Locales) == 0 {
		return Manifest{}, errors.New("theme: theme.yaml: locales must not be empty")
	}
	return m, nil
}
