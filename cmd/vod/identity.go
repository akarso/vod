package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	identitypg "github.com/akarso/vod/internal/identity/adapters/postgres"
	identityapp "github.com/akarso/vod/internal/identity/app"
	"github.com/akarso/vod/internal/identity/domain"
	"github.com/akarso/vod/internal/notification/adapters/logmail"
	"github.com/akarso/vod/internal/notification/adapters/smtp"
	notifapp "github.com/akarso/vod/internal/notification/app"
	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/db"
	"github.com/akarso/vod/internal/platform/doctor"
	"github.com/akarso/vod/internal/platform/theme"
)

// newMailer is the real SMTP relay when smtp_addr is set, otherwise a logger (development).
func newMailer(cfg config.Config, log *slog.Logger) (notifapp.Mailer, error) {
	if cfg.SMTPAddr == "" {
		log.Warn("smtp_addr is not set: e-mails (including sign-in links) are written to the log instead of being sent; use only in development")
		return logmail.Mailer{Log: log}, nil
	}
	return smtp.New(smtp.Config{Addr: cfg.SMTPAddr, User: cfg.SMTPUser, Password: cfg.SMTPPassword, From: cfg.SMTPFrom, TLS: cfg.SMTPTLS})
}

// loginMailer renders the sign-in e-mail with the theme and hands it to the mailer.
type loginMailer struct {
	engine func() (*theme.Engine, error)
	mail   notifapp.Mailer
	ttl    time.Duration
	site   string
}

func (m loginMailer) SendLoginLink(ctx context.Context, to, link string, _ domain.Scope, locale string) error {
	e, err := m.engine()
	if err != nil {
		return err
	}
	if locale == "" {
		locale = e.DefaultLocale()
	}
	subject, text, html, err := e.RenderEmail("login_link", locale, theme.EmailVM{SiteName: m.site, Locale: locale, Link: link, ExpiresMinutes: int(m.ttl / time.Minute)})
	if err != nil {
		return err
	}
	return m.mail.Send(ctx, notifapp.Message{To: to, Subject: subject, Text: text, HTML: html})
}

func newIdentity(pool *pgxpool.Pool, cfg config.Config, mail loginMailer, log *slog.Logger) *identityapp.Service {
	return identityapp.NewService(identitypg.NewRepo(pool), mail, identityapp.Options{BaseURL: cfg.BaseURL, ViewerAccounts: cfg.ViewerAccounts, Log: log, LinkTTL: mail.ttl})
}

// runAdminCreate creates an admin/editor or gives an existing user that role. No mail is sent.
func runAdminCreate(e env) error {
	fl := flag.NewFlagSet("admin:create", flag.ContinueOnError)
	fl.SetOutput(e.stderr)
	role := fl.String("role", "admin", "admin or editor")
	// Go's flag package stops at the first non-flag, so accept the e-mail before or after the flags.
	var email string
	args := e.args
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		email, args = args[0], args[1:]
	}
	if err := fl.Parse(args); err != nil {
		return err
	}
	if email == "" && fl.NArg() == 1 {
		email = fl.Arg(0)
	} else if fl.NArg() > 0 {
		return errors.New("usage: vod admin:create <email> [--role admin|editor]")
	}
	if email == "" {
		return errors.New("usage: vod admin:create <email> [--role admin|editor]")
	}
	r, err := domain.ParseRole(*role)
	if err != nil {
		return fmt.Errorf("invalid --role %q (want admin or editor)", *role)
	}
	pool, err := db.Open(e.ctx, e.cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	svc := identityapp.NewService(identitypg.NewRepo(pool), nil, identityapp.Options{})
	u, created, err := svc.CreateAdmin(e.ctx, email, r)
	if err != nil {
		return err
	}
	verb := "updated"
	if created {
		verb = "created"
	}
	_, err = fmt.Fprintf(e.stdout, "%s %s (%s). Sign in at %s/admin/login\n", verb, u.Email, u.Role, e.cfg.BaseURL)
	return err
}

// smtpCheck is the doctor's view of the mail setup.
func smtpCheck(cfg config.Config) doctor.Check {
	if cfg.SMTPAddr == "" {
		if !isLocalBaseURL(cfg.BaseURL) {
			return doctor.Check{Name: "smtp", Detail: "smtp_addr is not set and base_url is not localhost: sign-in links would be written to the log"}
		}
		return doctor.Check{Name: "smtp", OK: true, Detail: "info: smtp_addr not set, mails are only logged (development)"}
	}
	c, err := net.DialTimeout("tcp", cfg.SMTPAddr, 3*time.Second)
	if err != nil {
		return doctor.Check{Name: "smtp", Detail: err.Error()}
	}
	_ = c.Close()
	return doctor.Check{Name: "smtp", OK: true, Detail: fmt.Sprintf("%s reachable (tls=%s)", cfg.SMTPAddr, cfg.SMTPTLS)}
}

// purgeIdentity deletes expired sign-in links, sessions and request records every hour.
func purgeIdentity(ctx context.Context, svc *identityapp.Service, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		l, s, r, err := svc.Purge(ctx)
		if err != nil && ctx.Err() == nil {
			log.Error("identity purge", "error", err)
		} else if l+s+r > 0 {
			log.Info("identity purge", "links", l, "sessions", s, "requests", r)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
