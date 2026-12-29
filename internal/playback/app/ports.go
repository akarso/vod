package app

import "time"

// StreamURL is a signed prefix for one recording's stream directory:
// every file under it is reachable until TTL runs out.
type StreamURL struct {
	Base string // /stream/<expires>/<sig>/<sid>/<asset_id>/<dir>/
	TTL  time.Duration
}

// MediaURLSigner signs stream links (ADR-004); nginx checks them.
type MediaURLSigner interface {
	Sign(sid, assetID, dir string, now time.Time) (StreamURL, error)
}
