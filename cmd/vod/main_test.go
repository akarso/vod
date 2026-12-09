package main

import (
	"bytes"
	"context"
	"net/http"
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

func TestRun_DoctorFailsWhenDatabaseDown(t *testing.T) {
	var out bytes.Buffer
	getenv := func(k string) string {
		if k == "VOD_DATABASE_URL" {
			return "postgres://vod:vod@127.0.0.1:1/none?connect_timeout=1"
		}
		return ""
	}
	code := run(context.Background(), []string{"doctor"}, &out, &bytes.Buffer{}, getenv)
	if code != 1 || !strings.Contains(out.String(), "FAIL database") {
		t.Fatalf("code=%d out=%q", code, out.String())
	}
}

func TestRun_ServeReadyzReflectsDatabase(t *testing.T) {
	pool := testdb.New(t)
	getenv := func(k string) string {
		switch k {
		case "VOD_DATABASE_URL":
			return pool.Config().ConnString()
		case "VOD_HTTP_ADDR":
			return "127.0.0.1:18089"
		}
		return ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"serve"}, &bytes.Buffer{}, &bytes.Buffer{}, getenv) }()
	var status int
	for i := 0; i < 50; i++ {
		if resp, err := http.Get("http://127.0.0.1:18089/readyz"); err == nil {
			status = resp.StatusCode
			resp.Body.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("serve exit code %d", code)
	}
	if status != 200 {
		t.Fatalf("readyz status = %d, want 200", status)
	}
}
