package app

import (
	"context"
	"errors"
	"time"

	"github.com/akarso/vod/internal/media/domain"
)

// ErrLeaseLost: the job is no longer this encoder's (its lease ran out and
// the job was requeued, or it was finished elsewhere). Write nothing.
var ErrLeaseLost = errors.New("media: encoding lease lost")

// Claimed is a job the encoder took, with its asset and lease token.
type Claimed struct {
	Job   domain.Job
	Asset domain.Asset
	Token string
}

// EncodeResult is what a finished job stores on its asset.
type EncodeResult struct {
	Probe      domain.Probe
	Renditions []domain.Rendition
}

// JobStore is the encoder's queue. Every write after Claim is conditional
// on the lease token and returns ErrLeaseLost when the job is not held.
type JobStore interface {
	// RequeueExpired puts running jobs whose lease ran out back in the
	// queue; the third expiry fails the job (CodeInterrupted).
	RequeueExpired(ctx context.Context) (requeued, failed int, err error)
	// Claim takes the oldest queued job, or returns nil when there is none.
	Claim(ctx context.Context, owner string, lease time.Duration) (*Claimed, error)
	// Renew stores progress, extends the lease and reports whether
	// cancelling was requested.
	Renew(ctx context.Context, jobID, token string, progress float64, etaSeconds int, lease time.Duration) (cancel bool, err error)
	// Succeed finishes the job and marks the asset encoded. When the asset
	// was superseded meanwhile, the job is cancelled instead and
	// superseded is true: the output must be deleted.
	Succeed(ctx context.Context, jobID, token string, r EncodeResult) (superseded bool, err error)
	Fail(ctx context.Context, jobID, token, code, detail string) error
	Cancel(ctx context.Context, jobID, token string) error
	// Release puts the job back in the queue (planned shutdown).
	Release(ctx context.Context, jobID, token string) error
	// LiveTokens are the lease tokens of running jobs with a valid lease.
	LiveTokens(ctx context.Context) (map[string]bool, error)
	// Beat records that encoder owner is alive.
	Beat(ctx context.Context, owner string) error
}

// OutputInfo describes one encoded file.
type OutputInfo struct {
	Width, Height int
	DurationMS    int64
}

// Tools runs ffprobe and ffmpeg.
type Tools interface {
	// Probe reads the source; an unreadable file is a *domain.Rejection.
	Probe(ctx context.Context, path string) (domain.Probe, error)
	// Run runs ffmpeg with args until it ends or ctx is done (then it is
	// stopped). progress gets ffmpeg's out_time and speed as they come.
	Run(ctx context.Context, args []string, progress func(outMS int64, speed float64)) (stderrTail string, err error)
	// Output reads an encoded video file.
	Output(ctx context.Context, path string) (OutputInfo, error)
}

// WorkFiles is the encoder's part of storage_dir: work/ for attempts in
// progress, encoded/ for finished ones. Paths are absolute (for ffmpeg).
type WorkFiles interface {
	OriginalPath(key string) (string, error)
	// NewWork creates the attempt's empty directory work/<jobID>-<token>.
	NewWork(jobID, token string) (dir string, err error)
	// Publish renames workDir to encoded/<assetID>, replacing an earlier one.
	Publish(workDir, assetID string) error
	// RemoveWork deletes the attempt's directory; a missing one is not an error.
	RemoveWork(jobID, token string) error
	// WorkTokens are the lease tokens of the directories in work/.
	WorkTokens() ([]string, error)
	RemoveWorkToken(token string) error
	DeleteEncoded(assetID string) error
	Free() (int64, error)
}
