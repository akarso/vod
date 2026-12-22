package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/akarso/vod/internal/catalog/adapters/files"
	"github.com/akarso/vod/internal/catalog/adapters/postgres"
	"github.com/akarso/vod/internal/catalog/adapters/seed"
	"github.com/akarso/vod/internal/platform/db"
)

// runMediaImport loads a catalog seed (YAML) into the database. Idempotent; titles
// changed in the admin panel are left alone unless --force.
func runMediaImport(e env) error {
	args, force := e.args, false
	if len(args) == 2 && args[0] == "--force" {
		args, force = args[1:], true
	}
	if len(args) != 1 {
		return errors.New("usage: vod media:import [--force] <seed.yaml>")
	}
	engine, _, err := loadEngine(e.cfg)
	if err != nil {
		return err
	}
	f, err := os.Open(args[0])
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	doc, err := seed.Parse(f, seed.Options{DefaultLocale: e.cfg.DefaultLocale, Locales: engine.Locales(), MediaDir: e.cfg.MediaDir})
	if err != nil {
		return err
	}
	pool, err := db.Open(e.ctx, e.cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	res, err := postgres.ImportWith(e.ctx, pool, doc, postgres.ImportOptions{Force: force})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(e.stdout, "imported %d titles, %d collections, %d contributors\n", len(doc.Titles)-len(res.Skipped), len(doc.Collections), len(doc.Contributors)); err != nil {
		return err
	}
	if len(res.Skipped) > 0 {
		if _, err := fmt.Fprintf(e.stdout, "left alone (changed in the admin panel; --force overwrites them): %s\n", strings.Join(res.Skipped, ", ")); err != nil {
			return err
		}
	}
	return deleteDroppedPanelImages(e, res.DroppedPanelImages)
}

// deleteDroppedPanelImages removes panel uploads a forced import unlinked (after commit).
func deleteDroppedPanelImages(e env, paths []string) error {
	if len(paths) == 0 || e.cfg.MediaDir == "" {
		return nil
	}
	store, err := files.NewImageStore(e.cfg.MediaDir)
	if err != nil {
		return err
	}
	for _, p := range paths {
		if err := store.Delete(e.ctx, p); err != nil {
			_, _ = fmt.Fprintf(e.stderr, "could not delete %s: %v\n", p, err)
		}
	}
	_, err = fmt.Fprintf(e.stdout, "deleted %d panel images no longer used\n", len(paths))
	return err
}
