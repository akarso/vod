// Package domain holds the identity module's pure types (stdlib only).
package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/mail"
	"strings"
)

var (
	ErrNotFound     = errors.New("identity: not found")
	ErrInvalidLink  = errors.New("identity: invalid, used or expired link")
	ErrNoSession    = errors.New("identity: no valid session")
	ErrInvalidEmail = errors.New("identity: invalid e-mail address")
	ErrInvalidRole  = errors.New("identity: invalid role")
)

// Scope separates viewer sessions from admin sessions.
type Scope string

const (
	ScopeViewer Scope = "viewer"
	ScopeAdmin  Scope = "admin"
)

// Role of an admin-capable user. Empty = not an admin.
type Role string

const (
	RoleAdmin  Role = "admin"
	RoleEditor Role = "editor"
)

// ParseRole validates a role name.
func ParseRole(s string) (Role, error) {
	switch Role(s) {
	case RoleAdmin, RoleEditor:
		return Role(s), nil
	}
	return "", ErrInvalidRole
}

// Kind of an account: a shell is created implicitly from an e-mail (guest purchase or
// access code); a registered account is one the viewer signed in to on purpose.
type Kind string

const (
	KindShell      Kind = "shell"
	KindRegistered Kind = "registered"
)

// User is an account.
type User struct {
	ID       string
	Email    string
	Kind     Kind
	Role     Role
	Disabled bool
}

// IsAdmin reports whether the user may hold an admin session.
func (u User) IsAdmin() bool { return u.Role != "" && !u.Disabled }

// NormalizeEmail lower-cases and validates a bare address ("Name <a@b>" is rejected).
func NormalizeEmail(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > 254 {
		return "", ErrInvalidEmail
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || a.Name != "" {
		return "", ErrInvalidEmail
	}
	return s, nil
}

// NewToken returns a random URL-safe token and the hash that is stored instead of it.
func NewToken() (token string, hash []byte) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("identity: crypto/rand: " + err.Error()) // no safe fallback exists
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token)
}

// HashToken is the stored form of a token.
func HashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}
