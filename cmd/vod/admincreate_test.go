package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/platform/db/testdb"
)

func TestRun_AdminCreate(t *testing.T) {
	pool := testdb.New(t)
	getenv := func(k string) string {
		switch k {
		case "VOD_DATABASE_URL":
			return pool.Config().ConnString()
		case "VOD_BASE_URL":
			return "https://vod.example.pl"
		}
		return ""
	}
	run1 := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := run(context.Background(), append([]string{"admin:create"}, args...), &out, &errOut, getenv)
		return code, out.String(), errOut.String()
	}
	code, out, errOut := run1("Boss@Example.pl")
	if code != 0 || !strings.Contains(out, "created boss@example.pl (admin)") || !strings.Contains(out, "https://vod.example.pl/admin/login") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	code, out, _ = run1("boss@example.pl", "--role", "editor")
	if code != 0 || !strings.Contains(out, "updated boss@example.pl (editor)") {
		t.Fatalf("update: code=%d out=%q", code, out)
	}
	code, out, _ = run1("--role", "editor", "ed@example.pl")
	if code != 0 || !strings.Contains(out, "created ed@example.pl (editor)") {
		t.Fatalf("flags first: code=%d out=%q", code, out)
	}
	var role string
	if err := pool.QueryRow(context.Background(), `SELECT role FROM users WHERE email = 'boss@example.pl'`).Scan(&role); err != nil || role != "editor" {
		t.Fatalf("role = %q err=%v", role, err)
	}
	for _, bad := range [][]string{{}, {"not-an-email"}, {"a@b.pl", "--role", "root"}, {"a@b.pl", "extra"}} {
		if code, _, errOut := run1(bad...); code == 0 || errOut == "" {
			t.Errorf("%v: code=%d err=%q, want a readable failure", bad, code, errOut)
		}
	}
}
