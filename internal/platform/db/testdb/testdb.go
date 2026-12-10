// Package testdb gives tests an isolated, migrated PostgreSQL database.
package testdb

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpg "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/akarso/vod/internal/platform/db"
)

var (
	once    sync.Once
	baseURL string
	baseErr error
)

func start() {
	ctx := context.Background()
	c, err := tcpg.Run(ctx, "postgres:18-alpine",
		tcpg.WithDatabase("postgres"), tcpg.WithUsername("vod"), tcpg.WithPassword("vod"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2)),
	)
	if err != nil {
		baseErr = err
		return
	}
	baseURL, baseErr = c.ConnectionString(ctx, "sslmode=disable")
}

// New returns a pool on a fresh, fully migrated database. One container is shared per test binary.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("testdb: skipped in -short mode (needs Docker)")
	}
	once.Do(start)
	if baseErr != nil {
		t.Fatalf("testdb: start postgres: %v", baseErr)
	}
	ctx := context.Background()
	name := "t_" + strings.ReplaceAll(uuid.NewString(), "-", "")

	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s`, name)); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	dbURL := u.String()
	if err := db.Migrate(ctx, dbURL); err != nil {
		t.Fatal(err)
	}
	pool, err := db.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
