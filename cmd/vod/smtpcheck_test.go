package main

import (
	"strings"
	"testing"

	"github.com/akarso/vod/internal/notification/adapters/smtp/smtptest"
	"github.com/akarso/vod/internal/platform/config"
)

func TestSMTPCheck(t *testing.T) {
	if c := smtpCheck(config.Config{BaseURL: "http://localhost:8080"}); !c.OK || !strings.Contains(c.Detail, "info:") {
		t.Fatalf("unset: %+v", c)
	}
	if c := smtpCheck(config.Config{BaseURL: "http://staging.example.pl"}); c.OK {
		t.Fatalf("a non-localhost base_url without smtp must fail the check: %+v", c)
	}
	srv := smtptest.Start(t)
	if c := smtpCheck(config.Config{SMTPAddr: srv.Addr(), SMTPTLS: "none"}); !c.OK {
		t.Fatalf("reachable: %+v", c)
	}
	if c := smtpCheck(config.Config{SMTPAddr: "127.0.0.1:1", SMTPTLS: "none"}); c.OK {
		t.Fatalf("unreachable must fail: %+v", c)
	}
}

func TestIsLocalBaseURLIsLoopbackOnly(t *testing.T) {
	for in, want := range map[string]bool{
		"http://localhost:8080":    true,
		"http://LOCALHOST":         true,
		"http://127.0.0.1:8080":    true,
		"http://127.1.2.3":         true,
		"http://[::1]:8080":        true,
		"https://10.0.0.5":         false, // a LAN host: its logs may be shipped elsewhere
		"http://192.168.1.10:8080": false,
		"http://vod.local":         false,
		"http://vod.test":          false,
		"http://app.localhost":     false,
		"https://vod.example.pl":   false,
		"":                         false,
	} {
		if got := isLocalBaseURL(in); got != want {
			t.Errorf("isLocalBaseURL(%q) = %v, want %v", in, got, want)
		}
	}
}
