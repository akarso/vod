package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"

	"github.com/go-chi/chi/v5/middleware"

	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/httpx"
	"github.com/akarso/vod/internal/platform/i18n"
	"github.com/akarso/vod/internal/platform/logx"
	"github.com/akarso/vod/internal/platform/theme"
	defaulttheme "github.com/akarso/vod/web/themes/default"
	"github.com/akarso/vod/web/vendor"
)

// themeFS is the installation theme (VOD_THEME_DIR) overlaid on the embedded default.
// The directory is opened as an os.Root, so symlinks cannot lead outside it.
func themeFS(cfg config.Config) (fs.FS, error) {
	if cfg.ThemeDir == "" {
		return defaulttheme.FS, nil
	}
	root, err := os.OpenRoot(cfg.ThemeDir)
	if err != nil {
		return nil, fmt.Errorf("theme dir: %w", err)
	}
	return theme.Overlay(root.FS(), defaulttheme.FS), nil
}

// loadEngine builds the engine and the /static/ tree for the configured theme.
func loadEngine(cfg config.Config) (*theme.Engine, fs.FS, error) {
	tfs, err := themeFS(cfg)
	if err != nil {
		return nil, nil, err
	}
	return buildEngine(cfg, tfs)
}

func buildEngine(cfg config.Config, tfs fs.FS) (*theme.Engine, fs.FS, error) {
	bundle, err := i18n.Load(cfg.DefaultLocale, []fs.FS{defaulttheme.FS, tfs})
	if err != nil {
		return nil, nil, err
	}
	static := theme.NewStatic(tfs, vendor.FS)
	e, err := theme.NewEngine(tfs, bundle, static)
	if err != nil {
		return nil, nil, err
	}
	return e.WithBaseURL(cfg.BaseURL).WithAccounts(cfg.ViewerAccounts), static, nil
}

// defaultPreviewAddr is loopback only: preview shows full error details to clients.
const defaultPreviewAddr = "127.0.0.1:8081"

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
	addr := fl.String("addr", defaultPreviewAddr, "listen address")
	if err := fl.Parse(e.args); err != nil {
		return err
	}
	// Open the theme directory once; templates and assets are re-read from it on every request.
	tfs, err := themeFS(e.cfg)
	if err != nil {
		return err
	}
	_, static, err := buildEngine(e.cfg, tfs)
	if err != nil {
		return err
	}
	get := func() (*theme.Engine, error) {
		engine, _, err := buildEngine(e.cfg, tfs)
		if err != nil {
			return nil, err
		}
		return engine.WithLiveAssets(), nil
	}
	log := logx.New(e.cfg.LogLevel)
	h := theme.PreviewHandler(get, static, e.cfg.SiteName, log)
	return httpx.Serve(e.ctx, *addr, middleware.RequestID(h), log)
}
