package smtp_test

import (
	"context"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/notification/adapters/smtp"
	"github.com/akarso/vod/internal/notification/adapters/smtp/smtptest"
	"github.com/akarso/vod/internal/notification/app"
)

func TestSendMultipart(t *testing.T) {
	srv := smtptest.Start(t)
	m, err := smtp.New(smtp.Config{Addr: srv.Addr(), From: "VOD <no-reply@vod.example.pl>", TLS: "none"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Send(ctx, app.Message{To: "jan@example.pl", Subject: "Zaloguj się — żółć", Text: "link: https://x/y?token=abc", HTML: `<a href="https://x/y?token=abc">link</a>`}); err != nil {
		t.Fatal(err)
	}
	got := srv.Mail()
	if len(got) != 1 || got[0].From != "no-reply@vod.example.pl" || len(got[0].To) != 1 || got[0].To[0] != "jan@example.pl" {
		t.Fatalf("envelope: %+v", got)
	}
	msg, err := mail.ReadMessage(strings.NewReader(got[0].Data))
	if err != nil {
		t.Fatal(err)
	}
	subj, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if subj != "Zaloguj się — żółć" || msg.Header.Get("From") != "\"VOD\" <no-reply@vod.example.pl>" && !strings.Contains(msg.Header.Get("From"), "no-reply@vod.example.pl") {
		t.Fatalf("headers: subject=%q from=%q", subj, msg.Header.Get("From"))
	}
	mt, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/alternative" {
		t.Fatalf("content-type %q %v", mt, err)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	var types []string
	for {
		p, err := mr.NextPart()
		if err != nil {
			break
		}
		types = append(types, strings.Split(p.Header.Get("Content-Type"), ";")[0])
	}
	if len(types) != 2 || types[0] != "text/plain" || types[1] != "text/html" {
		t.Fatalf("parts = %v", types)
	}
	if msg.Header.Get("Message-Id") == "" || msg.Header.Get("Date") == "" {
		t.Fatalf("missing Message-ID/Date: %v", msg.Header)
	}
}

func TestSendRejectsHeaderInjection(t *testing.T) {
	srv := smtptest.Start(t)
	m, _ := smtp.New(smtp.Config{Addr: srv.Addr(), From: "no-reply@x.pl", TLS: "none"})
	for _, to := range []string{"a@b.pl\r\nBcc: evil@x.pl", "a@b.pl, c@d.pl", "Name <a@b.pl>", ""} {
		if err := m.Send(context.Background(), app.Message{To: to, Subject: "s", Text: "t"}); err == nil {
			t.Errorf("recipient %q must be rejected", to)
		}
	}
	if err := m.Send(context.Background(), app.Message{To: "a@b.pl", Subject: "x\r\nBcc: evil@x.pl", Text: "t"}); err != nil {
		t.Fatal(err)
	}
	if d := srv.Mail()[0].Data; strings.Contains(d, "\r\nBcc:") {
		t.Fatalf("subject injected a header:\n%s", d)
	}
}

func TestSendFailsFastWhenServerDown(t *testing.T) {
	m, _ := smtp.New(smtp.Config{Addr: "127.0.0.1:1", From: "a@b.pl", TLS: "none"})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.Send(ctx, app.Message{To: "a@b.pl", Subject: "s", Text: "t"}); err == nil {
		t.Fatal("want error")
	}
}

func TestNewValidates(t *testing.T) {
	if _, err := smtp.New(smtp.Config{Addr: "h:25", From: "not an address", TLS: "none"}); err == nil {
		t.Error("bad From")
	}
	if _, err := smtp.New(smtp.Config{Addr: "h:25", From: "a@b.pl", TLS: "ssl"}); err == nil {
		t.Error("bad TLS mode")
	}
}
