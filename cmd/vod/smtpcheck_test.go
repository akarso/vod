package main

import (
	"strings"
	"testing"

	"github.com/akarso/vod/internal/notification/adapters/smtp/smtptest"
	"github.com/akarso/vod/internal/platform/config"
)

func TestSMTPCheck(t *testing.T) {
	if c := smtpCheck(config.Config{}); !c.OK || !strings.Contains(c.Detail, "info:") {
		t.Fatalf("unset: %+v", c)
	}
	if c := smtpCheck(config.Config{BaseURL: "https://vod.example.pl"}); c.OK {
		t.Fatalf("https without smtp must fail the check: %+v", c)
	}
	srv := smtptest.Start(t)
	if c := smtpCheck(config.Config{SMTPAddr: srv.Addr(), SMTPTLS: "none"}); !c.OK {
		t.Fatalf("reachable: %+v", c)
	}
	if c := smtpCheck(config.Config{SMTPAddr: "127.0.0.1:1", SMTPTLS: "none"}); c.OK {
		t.Fatalf("unreachable must fail: %+v", c)
	}
}
