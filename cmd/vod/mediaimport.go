package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/akarso/vod/internal/catalog/adapters/postgres"
	"github.com/akarso/vod/internal/catalog/adapters/seed"
	"github.com/akarso/vod/internal/platform/db"
)

// runMediaImport loads a catalog seed (YAML) into the database. Idempotent.
func runMediaImport(e env) error {
	if len(e.args) != 1 {
		return errors.New("usage: vod media:import <seed.yaml>")
	}
	engine, _, err := loadEngine(e.cfg)
	if err != nil {
		return err
	}
	f, err := os.Open(e.args[0])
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
	if err := postgres.Import(e.ctx, pool, doc); err != nil {
		return err
	}
	_, err = fmt.Fprintf(e.stdout, "imported %d titles, %d collections, %d contributors\n", len(doc.Titles), len(doc.Collections), len(doc.Contributors))
	return err
}
