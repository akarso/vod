// Package securelink signs stream links the way nginx's secure_link
// module checks them (ADR-004).
package securelink

import (
	"crypto/md5" //nolint:gosec // the only hash secure_link_md5 offers; see ADR-004
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/akarso/vod/internal/playback/app"
	"github.com/akarso/vod/internal/playback/domain"
)

// CheckSessionID is the session id of vod doctor's check link.
const CheckSessionID = "doctorcheck00000000000"

var (
	secretRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43,}$`)
	assetRe  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	dirRe    = regexp.MustCompile(`^stream(-[0-9]+)?$`)
)

// ValidSecret reports whether s may be the stream secret: base64url
// characters only (others would break nginx's quoting), at least 43
// (32 random bytes).
func ValidSecret(s string) bool { return secretRe.MatchString(s) }

// Signer signs links that live for ttl.
type Signer struct {
	secret string
	ttl    time.Duration
}

func New(secret string, ttl time.Duration) (*Signer, error) {
	if !ValidSecret(secret) {
		return nil, errors.New("securelink: stream secret must be at least 43 characters of A-Z, a-z, 0-9, _ and -")
	}
	if ttl <= 0 {
		return nil, errors.New("securelink: ttl must be positive")
	}
	return &Signer{secret: secret, ttl: ttl}, nil
}

var _ app.MediaURLSigner = (*Signer)(nil)

// Sign signs the stream directory dir of assetID for session sid. The
// signed text is "<expires><sid><asset_id><dir> <secret>": unambiguous
// because sid and asset_id have fixed lengths and dir comes last.
func (s *Signer) Sign(sid, assetID, dir string, now time.Time) (app.StreamURL, error) {
	if !domain.ValidSessionID(sid) || !assetRe.MatchString(assetID) || !dirRe.MatchString(dir) {
		return app.StreamURL{}, fmt.Errorf("securelink: refused %q %q %q", sid, assetID, dir)
	}
	exp, sig := s.sig(sid, assetID, dir, now)
	return app.StreamURL{Base: fmt.Sprintf("/stream/%s/%s/%s/%s/%s/", exp, sig, sid, assetID, dir), TTL: s.ttl}, nil
}

// CheckPath is a signed link to the check file serve writes
// (encoded/_check/stream/check.m3u8), for vod doctor.
func (s *Signer) CheckPath(now time.Time) string {
	exp, sig := s.sig(CheckSessionID, "_check", "stream", now)
	return fmt.Sprintf("/stream/%s/%s/%s/_check/stream/check.m3u8", exp, sig, CheckSessionID)
}

func (s *Signer) sig(sid, asset, dir string, now time.Time) (exp, sig string) {
	exp = strconv.FormatInt(now.Add(s.ttl).Unix(), 10)
	h := md5.Sum([]byte(exp + sid + asset + dir + " " + s.secret)) //nolint:gosec // see import
	return exp, base64.RawURLEncoding.EncodeToString(h[:])
}
