package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"

	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/httpx"
	"github.com/akarso/vod/internal/platform/i18n"
	"github.com/akarso/vod/internal/platform/logx"
	"github.com/akarso/vod/internal/platform/theme"
	"github.com/akarso/vod/internal/platform/version"
	defaulttheme "github.com/akarso/vod/web/themes/default"
	"github.com/akarso/vod/web/vendor"
)

// themeFS is the installation theme (VOD_THEME_DIR) overlaid on the embedded default.
func themeFS(cfg config.Config) fs.FS {
	if cfg.ThemeDir == "" {
		return defaulttheme.FS
	}
	return theme.Overlay(os.DirFS(cfg.ThemeDir), defaulttheme.FS)
}

func loadEngine(cfg config.Config) (*theme.Engine, fs.FS, error) {
	tfs := themeFS(cfg)
	bundle, err := i18n.Load(cfg.DefaultLocale, []fs.FS{defaulttheme.FS, tfs})
	if err != nil {
		return nil, nil, err
	}
	e, err := theme.NewEngine(tfs, bundle, version.Version)
	if err != nil {
		return nil, nil, err
	}
	return e, tfs, nil
}

func runThemeCheck(e env) error {
	engine, _, err := loadEngine(e.cfg)
	if err != nil {
		return err
	}
	errs := theme.Check(engine)
	if len(errs) == 0 {
		fmt.Fprintf(e.stdout, "theme %q OK (contract %d)\n", engine.Manifest().Name, theme.ContractVersion)
		return nil
	}
	return errors.Join(errs...)
}

func runThemeFixtures(e env) error {
	engine, _, err := loadEngine(e.cfg)
	if err != nil {
		return err
	}
	out := map[string]map[string]any{}
	for _, page := range theme.ContractPages {
		out[page] = map[string]any{}
		for _, loc := range engine.Locales() {
			vm, err := engine.Fixture(page, loc)
			if err != nil {
				return err
			}
			out[page][loc] = vm
		}
	}
	enc := json.NewEncoder(e.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// runThemePreview serves the theme on fixtures without a database; templates reload on every request.
func runThemePreview(e env) error {
	fl := flag.NewFlagSet("theme:preview", flag.ContinueOnError)
	addr := fl.String("addr", ":8081", "listen address")
	if err := fl.Parse(e.args); err != nil {
		return err
	}
	if _, _, err := loadEngine(e.cfg); err != nil {
		return err
	}
	get := func() (*theme.Engine, error) {
		engine, _, err := loadEngine(e.cfg)
		return engine, err
	}
	h := theme.Handler(get, theme.NewStatic(themeFS(e.cfg), vendor.FS), e.cfg.SiteName)
	log := logx.New(e.cfg.LogLevel)
	return httpx.Serve(e.ctx, *addr, http.Handler(h), log)
}
