package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/notification/adapters/smtp/smtptest"
	"github.com/akarso/vod/internal/platform/db/testdb"
)

func TestRun_ServeCatalogAfterImport(t *testing.T) {
	pool := testdb.New(t)
	getenv, file, _ := importEnv(t, pool.Config().ConnString())
	addr := freeLocalAddr(t)
	smtpSrv := smtptest.Start(t)
	env := func(k string) string {
		switch k {
		case "VOD_HTTP_ADDR":
			return addr
		case "VOD_BASE_URL":
			return "https://vod.example.pl"
		case "VOD_SMTP_ADDR":
			return smtpSrv.Addr()
		case "VOD_SMTP_TLS":
			return "none"
		case "VOD_SMTP_FROM":
			return "no-reply@vod.example.pl"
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

	client := &http.Client{Timeout: 5 * time.Second}
	var body string
	for i := 0; i < 50; i++ {
		resp, err := client.Get("http://" + addr + "/en/catalog/wesele")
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
	resp, err := client.Get("http://" + addr + "/media/wesele.jpg")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("media: %v %v", resp, err)
	}
	resp.Body.Close()
	resp, err = client.Get("http://" + addr + "/nie-ma")
	if err != nil || resp.StatusCode != 404 {
		t.Fatalf("unknown: %v %v", resp, err)
	}
	resp.Body.Close()
}

func freeLocalAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func TestRun_ServeRefusesNonLocalWithoutSMTP(t *testing.T) {
	pool := testdb.New(t)
	var errOut bytes.Buffer
	getenv := func(k string) string {
		switch k {
		case "VOD_DATABASE_URL":
			return pool.Config().ConnString()
		case "VOD_BASE_URL":
			return "https://vod.example.pl"
		}
		return ""
	}
	if code := run(context.Background(), []string{"serve"}, io.Discard, &errOut, getenv); code != 1 || !strings.Contains(errOut.String(), "smtp_addr is required unless") {
		t.Fatalf("code=%d err=%q", code, errOut.String())
	}
}
