// Package logmail "sends" mail by logging it: for development without an SMTP relay.
package logmail

import (
	"context"
	"log/slog"

	"github.com/akarso/vod/internal/notification/app"
)

// Mailer implements app.Mailer.
type Mailer struct{ Log *slog.Logger }

// Send logs the whole message, including links: never use it in production.
func (m Mailer) Send(_ context.Context, msg app.Message) error {
	m.Log.Warn("mail not sent (no smtp_addr configured); logged instead", "to", msg.To, "subject", msg.Subject, "text", msg.Text)
	return nil
}
