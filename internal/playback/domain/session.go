package domain

import (
	"crypto/rand"
	"encoding/base64"
	"time"
)

// Kind is who a playback session is for.
type Kind string

const (
	KindPreview Kind = "preview" // an editor in the admin panel
	KindViewer  Kind = "viewer"  // a viewer on the site (PR 3)
)

const (
	// SessionMaxAge: a session older than this is not renewed; the
	// player opens a new one, so one session stays one viewing.
	SessionMaxAge = 12 * time.Hour
	// NewSessionsPerHour caps new sessions per account.
	NewSessionsPerHour = 30
	// DefaultStreamDir is the stream directory of a recording packaged
	// before versioned directories (all of them in PR 1).
	DefaultStreamDir = "stream"
)

// Session is one opening of a player for one recording. Its id goes into
// every stream link (and nginx's log), so a link names the session and,
// through it, the account.
type Session struct {
	ID        string
	Kind      Kind
	AccountID string
	TitleID   string
	AssetID   string
	StreamDir string
	CreatedAt time.Time
}

// NewSessionID is 16 random bytes in base64url: 22 characters. The
// signed text relies on this fixed length.
func NewSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b)
}

// ValidSessionID reports whether s has the form NewSessionID makes.
func ValidSessionID(s string) bool {
	if len(s) != 22 {
		return false
	}
	for _, c := range s {
		if !base64URLChar(c) {
			return false
		}
	}
	return true
}

func base64URLChar(c rune) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}
