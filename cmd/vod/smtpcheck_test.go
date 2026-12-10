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
