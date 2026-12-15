// Package db provides the pgx pool, transactions and migrations.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"runtime"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/akarso/vod/migrations"
)

// DefaultMaxConns is the pool size per process when the URL sets no pool_max_conns.
// pgxpool's own default, max(4, NumCPU), leaves a 2-vCPU host one connection for the site
// while the sign-in limit checks (up to 4 at once) are busy. Every process opens its own
// pool (serve, worker, CLI commands), so size Postgres' max_connections for the sum.
const DefaultMaxConns = 10

// Open creates a pool and verifies connectivity. pool_max_conns in the URL overrides
// DefaultMaxConns.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("db: open: %w", err)
	}
	// pgxpool leaves its own default, max(4, NumCPU), when the string sets no pool_max_conns.
	// Setting exactly that value by hand is indistinguishable, and gets DefaultMaxConns. This
	// copies pgx's current default: TestOpen_PoolSize guards it across pgx upgrades. On
	// hosts with more than 10 cores DefaultMaxConns is below pgx's own default; intended.
	if cfg.MaxConns == int32(max(4, runtime.NumCPU())) {
		cfg.MaxConns = DefaultMaxConns
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("db: open: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: ping: %w", err)
	}
	return pool, nil
}

// Migrate applies all pending migrations.
func Migrate(ctx context.Context, url string) error {
	cfg, err := pgxpoolConfig(url)
	if err != nil {
		return err
	}
	sqlDB := stdlib.OpenDB(*cfg)
	defer sqlDB.Close()
	if err := migrateSQL(ctx, sqlDB); err != nil {
		return err
	}
	return migrateRiver(ctx, url)
}

func migrateRiver(ctx context.Context, url string) error {
	pool, err := Open(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	m, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		return fmt.Errorf("db: river migrator: %w", err)
	}
	if _, err := m.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("db: river migrate: %w", err)
	}
	return nil
}

func migrateSQL(ctx context.Context, sqlDB *sql.DB) error {
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS)
	if err != nil {
		return fmt.Errorf("db: migrations: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("db: migrate up: %w", err)
	}
	return nil
}
