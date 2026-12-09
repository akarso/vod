package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/platform/db/testdb"
)

func TestRun_Version(t *testing.T) {
	var out bytes.Buffer
	code := run(context.Background(), []string{"version"}, &out, &bytes.Buffer{}, func(string) string { return "" })
	if code != 0 || !strings.Contains(out.String(), "vod ") {
		t.Fatalf("code=%d out=%q", code, out.String())
	}
}

func TestRun_UnknownCommandIsUsageError(t *testing.T) {
	var errOut bytes.Buffer
	code := run(context.Background(), []string{"nope"}, &bytes.Buffer{}, &errOut, func(string) string { return "" })
	if code != 2 || !strings.Contains(errOut.String(), "usage") {
		t.Fatalf("code=%d err=%q", code, errOut.String())
	}
}

func TestRun_NoArgsIsUsageError(t *testing.T) {
	code := run(context.Background(), nil, &bytes.Buffer{}, &bytes.Buffer{}, func(string) string { return "" })
	if code != 2 {
		t.Fatalf("code=%d", code)
	}
}

func TestRun_MissingDatabaseURLIsReadableError(t *testing.T) {
	var errOut bytes.Buffer
	code := run(context.Background(), []string{"serve"}, &bytes.Buffer{}, &errOut, func(string) string { return "" })
	if code != 1 || !strings.Contains(errOut.String(), "DATABASE_URL") {
		t.Fatalf("code=%d err=%q", code, errOut.String())
	}
}

func TestRun_MigrateAppliesMigrations(t *testing.T) {
	pool := testdb.New(t)
	var errOut bytes.Buffer
	getenv := func(k string) string {
		if k == "VOD_DATABASE_URL" {
			return pool.Config().ConnString()
		}
		return ""
	}
	if code := run(context.Background(), []string{"migrate"}, &bytes.Buffer{}, &errOut, getenv); code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut.String())
	}
}

func TestRun_WorkerStopsOnContextCancel(t *testing.T) {
	pool := testdb.New(t)
	getenv := func(k string) string {
		if k == "VOD_DATABASE_URL" {
			return pool.Config().ConnString()
		}
		return ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"worker"}, &bytes.Buffer{}, &bytes.Buffer{}, getenv) }()
	time.Sleep(500 * time.Millisecond)
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("code=%d", code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("worker did not stop")
	}
}
