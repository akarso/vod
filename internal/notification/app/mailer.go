// Package app holds the notification ports.
package app

import "context"

// Message is one e-mail. HTML may be empty (plain text only).
type Message struct {
	To      string // bare address
	Subject string
	Text    string
	HTML    string
}

// Mailer sends e-mail. Implementations: adapters/smtp (real), adapters/logmail (dev).
type Mailer interface {
	Send(ctx context.Context, m Message) error
}
