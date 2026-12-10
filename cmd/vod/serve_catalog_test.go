package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/platform/db/testdb"
)

func TestRun_ServeCatalogAfterImport(t *testing.T) {
	pool := testdb.New(t)
	getenv, file, media := importEnv(t, pool.Config().ConnString())
	addr := "127.0.0.1:18095"
	env := func(k string) string {
		switch k {
		case "VOD_HTTP_ADDR":
			return addr
		case "VOD_BASE_URL":
			return "https://vod.example.pl"
		}
		return getenv(k)
	}
	if code := run(context.Background(), []string{"media:import", file}, io.Discard, io.Discard, env); code != 0 {
		t.Fatal("import failed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	var errOut bytes.Buffer
	go func() { done <- run(ctx, []string{"serve"}, io.Discard, &errOut, env) }()
	defer func() { cancel(); <-done }()
	_ = media

	var body string
	for i := 0; i < 50; i++ {
		resp, err := http.Get("http://" + addr + "/en/catalog/wesele")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 {
				body = string(b)
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(body, "The Wedding") || !strings.Contains(body, "https://vod.example.pl/en/catalog/wesele") {
		t.Fatalf("title page: %q (stderr %q)", body, errOut.String())
	}
	resp, err := http.Get("http://" + addr + "/media/wesele.jpg")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("media: %v %v", resp, err)
	}
	resp.Body.Close()
	resp, _ = http.Get("http://" + addr + "/nie-ma")
	if resp.StatusCode != 404 {
		t.Fatalf("unknown: %d", resp.StatusCode)
	}
	resp.Body.Close()
}
