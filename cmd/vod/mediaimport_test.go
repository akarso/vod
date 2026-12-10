package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/db/testdb"
)

const importYAML = `
titles:
  - slug: wesele
    published: true
    translations: {pl: {name: Wesele}, en: {name: The Wedding}}
    images: [wesele.jpg]
`

func importEnv(t *testing.T, dbURL string) (func(string) string, string, string) {
	t.Helper()
	media := t.TempDir()
	if err := os.WriteFile(filepath.Join(media, "wesele.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "seed.yaml")
	if err := os.WriteFile(file, []byte(importYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	return func(k string) string {
		switch k {
		case "VOD_DATABASE_URL":
			return dbURL
		case "VOD_MEDIA_DIR":
			return media
		}
		return ""
	}, file, media
}

func TestRun_MediaImportTwice(t *testing.T) {
	pool := testdb.New(t)
	getenv, file, _ := importEnv(t, pool.Config().ConnString())
	for i := 0; i < 2; i++ {
		var out, errOut bytes.Buffer
		if code := run(context.Background(), []string{"media:import", file}, &out, &errOut, getenv); code != 0 {
			t.Fatalf("run %d: code=%d err=%q", i, code, errOut.String())
		}
		if !strings.Contains(out.String(), "1 titles") {
			t.Fatalf("summary = %q", out.String())
		}
	}
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM titles`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("titles = %d err=%v", n, err)
	}
}

func TestRun_MediaImportValidationError(t *testing.T) {
	pool := testdb.New(t)
	getenv, file, media := importEnv(t, pool.Config().ConnString())
	if err := os.Remove(filepath.Join(media, "wesele.jpg")); err != nil {
		t.Fatal(err)
	}
	var errOut bytes.Buffer
	if code := run(context.Background(), []string{"media:import", file}, &bytes.Buffer{}, &errOut, getenv); code != 1 || !strings.Contains(errOut.String(), "wesele.jpg") {
		t.Fatalf("code=%d err=%q", code, errOut.String())
	}
	if code := run(context.Background(), []string{"media:import"}, &bytes.Buffer{}, &errOut, getenv); code != 1 || !strings.Contains(errOut.String(), "usage") {
		t.Fatalf("no file: code=%d err=%q", code, errOut.String())
	}
}
