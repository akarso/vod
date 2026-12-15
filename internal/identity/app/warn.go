package app

import (
	"github.com/akarso/vod/internal/identity/domain"
)

// warn logs a refusal at most once per 10 s per scope and message, with the number not
// logged since: a flood must not become a log flood.
func (s *Service) warn(scope domain.Scope, msg string, args ...any) {
	ok, skipped := s.warns.Allow(string(scope) + " " + msg)
	if !ok {
		return
	}
	s.o.Log.Warn(msg, append([]any{"scope", scope}, append(args, "not_logged_since_last", skipped)...)...)
}
