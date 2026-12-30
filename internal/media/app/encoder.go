package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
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
	// Renditions are the stored rungs when the asset is encoded or ready
	// already (the job only packages); empty otherwise.
	Renditions []domain.Rendition
}

// ReadyResult is what Ready did. Superseded: a newer upload replaced the
// asset meanwhile, the job was cancelled and its output must be deleted.
// Replaced: the assets this one replaced (the title's previous ready one),
// whose files may go.
type ReadyResult struct {
	Superseded bool
	// DirGone: the reserved stream directory's row is gone; nothing changed
	// and the job is back in the queue.
	DirGone  bool
	Replaced []domain.Asset
	// PrevReady is the recording viewers watched until this Ready, "" if
	// none: only it can have running sessions.
	PrevReady string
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
	// MarkEncoded stores the encoding on the asset (state encoded) and
	// keeps the job running for packaging. When the asset was superseded
	// meanwhile, the job is cancelled instead and superseded is true: the
	// output must be deleted.
	MarkEncoded(ctx context.Context, jobID, token string, r EncodeResult) (superseded bool, err error)
	// Subtitles are the asset's subtitles by language and their revision,
	// read together.
	Subtitles(ctx context.Context, jobID, token string) (subs []domain.Subtitle, rev int, err error)
	// Ready finishes the job. An encoded asset becomes ready and supersedes
	// the title's other assets, in one transaction with AssetReady; a ready
	// one (a repack) stays as it is. When the subtitles changed since rev
	// was read, a repack is queued in the same transaction.
	Ready(ctx context.Context, jobID, token string, subtitlesRev int, dir string) (ReadyResult, error)
	// ReserveStreamDir records the held job's next stream directory
	// (stream-<n>) as pending and names the asset's current one ("" if none).
	ReserveStreamDir(ctx context.Context, jobID, token string) (dir, current string, err error)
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

// Tools runs ffprobe, ffmpeg and Shaka Packager.
type Tools interface {
	// Probe reads the source; an unreadable file is a *domain.Rejection.
	Probe(ctx context.Context, path string) (domain.Probe, error)
	// Run runs ffmpeg with args until it ends or ctx is done (then it is
	// stopped). progress gets ffmpeg's out_time and speed as they come.
	Run(ctx context.Context, args []string, progress func(outMS int64, speed float64)) (stderrTail string, err error)
	// Output reads an encoded video file.
	Output(ctx context.Context, path string) (OutputInfo, error)
	// Duration is the length of any media file (also audio only), in ms.
	Duration(ctx context.Context, path string) (int64, error)
	// Package runs Shaka Packager with args (see domain.PackageArgs).
	Package(ctx context.Context, args []string) (stderrTail string, err error)
}

// WorkFiles is the encoder's part of storage_dir: work/ for attempts in
// progress, encoded/ for finished ones. Paths are absolute (for ffmpeg).
type WorkFiles interface {
	OriginalPath(key string) (string, error)
	// DeleteOriginal removes an original; a missing one is not an error.
	DeleteOriginal(key string) error
	// NewWork creates the attempt's empty directory work/<jobID>-<token>.
	NewWork(jobID, token string) (dir string, err error)
	// Publish renames workDir to encoded/<assetID>, replacing an earlier one.
	Publish(workDir, assetID string) error
	// EncodedPath is the directory encoded/<assetID>.
	EncodedPath(assetID string) (string, error)
	// PublishStream moves streamDir, work/<attempt>/stream-<n>, to
	// encoded/<assetID>/stream-<n>; it never replaces a published one.
	PublishStream(streamDir, assetID string) error
	// LinkUnchanged hard-links each file of streamDir that is the same as
	// in encoded/<assetID>/<current> to it and returns the bytes saved.
	// progress is called as the comparison goes on.
	LinkUnchanged(ctx context.Context, streamDir, assetID, current string, progress func()) (int64, error)
	// DeleteStreamDir removes encoded/<assetID>/<dir>; a missing one is
	// not an error.
	DeleteStreamDir(assetID, dir string) error
	// DeleteRenditions removes everything of encoded/<assetID> but its
	// stream directories.
	DeleteRenditions(assetID string) error
	// RemoveWork deletes the attempt's directory; a missing one is not an error.
	RemoveWork(jobID, token string) error
	// WorkTokens are the lease tokens of the directories in work/.
	WorkTokens() ([]string, error)
	RemoveWorkToken(token string) error
	DeleteEncoded(assetID string) error
	Free() (int64, error)
}

// EncoderConfig tunes the encoder process.
type EncoderConfig struct {
	Owner        string // host:pid, stored with the lease
	Preset       string // x264 preset
	AudioLang    string // ISO 639-2
	ReserveBytes int64  // free space to leave in storage_dir
	Concurrency  int    // jobs at once
	Poll         time.Duration
	Renew        time.Duration
	Lease        time.Duration
	Stall        time.Duration // no progress this long fails the job; 0: 10 min
	FinalWrite   time.Duration // budget of each write that ends a job; 0: 10 s
}

// sweepEvery is how often orphan attempt directories are removed.
const sweepEvery = time.Hour

// finalWrite bounds the store writes that end a job; they run even when
// the encoder is shutting down.
const finalWrite = 10 * time.Second

var (
	errCancelRequested = errors.New("cancel requested")
	errLost            = errors.New("lease lost")
	errStalled         = errors.New("no progress")
	errStopping        = errors.New("encoder stopping")
)

// defaultStall is how long ffprobe or ffmpeg may go without progress.
const defaultStall = 10 * time.Minute

// Encoder takes queued jobs and encodes their originals.
type Encoder struct {
	js  JobStore
	t   Tools
	f   WorkFiles
	c   EncoderConfig
	log *slog.Logger
}

// NewEncoder builds the encoder; a nil log uses slog.Default.
func NewEncoder(js JobStore, t Tools, f WorkFiles, c EncoderConfig, log *slog.Logger) *Encoder {
	if log == nil {
		log = slog.Default()
	}
	if c.Concurrency < 1 {
		c.Concurrency = 1
	}
	if c.Stall <= 0 {
		c.Stall = defaultStall
	}
	if c.FinalWrite <= 0 {
		c.FinalWrite = finalWrite
	}
	return &Encoder{js: js, t: t, f: f, c: c, log: log}
}

// Run works until ctx ends. Jobs running then are stopped and put back in
// the queue. It returns nil after a clean stop.
func (e *Encoder) Run(ctx context.Context) error {
	if err := e.SweepWork(ctx); err != nil {
		e.log.Error("encoder.sweep_failed", "error", err)
	}
	var wg sync.WaitGroup
	for range e.c.Concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.work(ctx)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		e.housekeeping(ctx)
	}()
	wg.Wait()
	return nil
}

func (e *Encoder) work(ctx context.Context) {
	for ctx.Err() == nil {
		ok, err := e.Step(ctx)
		if err != nil && ctx.Err() == nil {
			e.log.Error("encoder.step_failed", "error", err)
		}
		if ok {
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(e.c.Poll):
		}
	}
}

func (e *Encoder) housekeeping(ctx context.Context) {
	beat := time.NewTicker(e.c.Poll)
	defer beat.Stop()
	sweep := time.NewTicker(sweepEvery)
	defer sweep.Stop()
	for {
		if err := e.js.Beat(ctx, e.c.Owner); err != nil && ctx.Err() == nil {
			e.log.Warn("encoder.beat_failed", "error", err)
		}
		// also while the workers are busy: another encoder's dead job
		// must not wait for this one's hours-long job to end
		if err := e.requeueExpired(ctx); err != nil && ctx.Err() == nil {
			e.log.Warn("encoder.requeue_failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-beat.C:
		case <-sweep.C:
			if err := e.SweepWork(ctx); err != nil && ctx.Err() == nil {
				e.log.Error("encoder.sweep_failed", "error", err)
			}
		}
	}
}

// SweepWork removes attempt directories whose lease is not live: left
// behind by an encoder that died.
func (e *Encoder) SweepWork(ctx context.Context) error {
	tokens, err := e.f.WorkTokens()
	if err != nil {
		return err
	}
	if len(tokens) == 0 {
		return nil
	}
	live, err := e.js.LiveTokens(ctx)
	if err != nil {
		return err
	}
	for _, tok := range tokens {
		if live[tok] {
			continue
		}
		if err := e.f.RemoveWorkToken(tok); err != nil {
			return err
		}
		e.log.Info("encoder.dead_work_removed", "token", tok)
	}
	return nil
}

// Step requeues expired jobs, then takes and processes one job. It
// reports whether there was a job.
func (e *Encoder) Step(ctx context.Context) (bool, error) {
	// Also on every beat (housekeeping); here too on purpose, so a job
	// freed by a dead encoder can be claimed in this same step.
	if err := e.requeueExpired(ctx); err != nil {
		return false, err
	}
	c, err := e.js.Claim(ctx, e.c.Owner, e.c.Lease)
	if err != nil || c == nil {
		return false, err
	}
	e.process(ctx, c)
	return true, nil
}

// requeueExpired puts jobs of dead encoders back in the queue (or fails
// them after the third time) and removes their attempt directories.
func (e *Encoder) requeueExpired(ctx context.Context) error {
	n, f, err := e.js.RequeueExpired(ctx)
	if err != nil || n+f == 0 {
		return err
	}
	e.log.Warn("encoder.expired_leases", "requeued", n, "failed", f)
	// The dead encoder's attempt directory holds disk space we need now.
	if err := e.SweepWork(ctx); err != nil && ctx.Err() == nil {
		e.log.Error("encoder.sweep_failed", "error", err)
	}
	return nil
}

// progress is the latest ffmpeg position, shared with the renew loop,
// with when it last moved and when the lease was last confirmed.
type progress struct {
	mu        sync.Mutex
	frac      float64
	etaS      int
	total     int64
	outMS     int64
	moved     time.Time
	confirmed time.Time
}

func newProgress() *progress {
	now := time.Now()
	return &progress{moved: now, confirmed: now} // the claim confirms the lease
}

// touch marks a step forward that ffmpeg's position does not show.
func (p *progress) touch() { p.mu.Lock(); p.moved = time.Now(); p.mu.Unlock() }

func (p *progress) since() (moved, confirmed time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Since(p.moved), time.Since(p.confirmed)
}

func (p *progress) confirm() { p.mu.Lock(); p.confirmed = time.Now(); p.mu.Unlock() }

func (p *progress) set(outMS int64, speed float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if outMS > p.outMS {
		p.outMS, p.moved = outMS, time.Now()
	}
	if p.total <= 0 {
		return
	}
	p.frac = math.Min(float64(outMS)/float64(p.total), 1) * encodingShare
	if speed > 0 {
		p.etaS = int(float64(p.total-outMS) / 1000 / speed)
	}
}

// Encoding takes progress up to encodingShare; packaging, seconds long,
// shows packagingProgress.
const (
	encodingShare     = 0.98
	packagingProgress = 0.99
)

// packaging marks the start of packaging: a step forward, at 0.99.
func (p *progress) packaging() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frac, p.etaS, p.moved = packagingProgress, 0, time.Now()
}

func (p *progress) get() (float64, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.frac, p.etaS
}

// failure ends a job with a code (and keeps going: not a system error).
type failure struct{ code, detail string }

func (f *failure) Error() string { return f.code + ": " + f.detail }

// process runs a job in two steps: encoding (unless the asset is encoded
// already and its files are there), which ends in a durable "encoded",
// then packaging, which ends in "ready".
func (e *Encoder) process(ctx context.Context, c *Claimed) {
	log := e.log.With("job_id", c.Job.ID, "asset_id", c.Asset.ID)
	jobCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	prog := newProgress()
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		e.renew(jobCtx, cancel, c, prog, log)
	}()
	stopRenew := func() { cancel(nil); <-renewDone }
	defer stopRenew()
	defer func() {
		if err := e.f.RemoveWork(c.Job.ID, c.Token); err != nil {
			log.Error("encoder.remove_work_failed", "error", err)
		}
	}()

	if c.Asset.State == domain.StateReady && !e.haveEncoding(c, log) {
		// Encoding again would replace encoded/<id>, with the stream viewers watch.
		stopRenew()
		e.conclude(ctx, c, prog, nil, &failure{domain.CodeFilesMissing, "encoded files missing; run vod media:reencode"}, domain.CodeFilesMissing, log, nil)
		return
	}
	if !e.haveEncoding(c, log) {
		res, workDir, err := e.encode(jobCtx, c, prog)
		if cause := context.Cause(jobCtx); err != nil || cause != nil {
			stopRenew() // before the final write
			e.conclude(ctx, c, prog, cause, err, domain.CodeFFmpeg, log, nil)
			return
		}
		// The renew loop keeps the lease: the job goes on to packaging.
		goOn := e.conclude(ctx, c, prog, nil, nil, "", log, func(final context.Context) (bool, error) {
			if err := e.f.Publish(workDir, c.Asset.ID); err != nil {
				log.Error("encoder.publish_failed", "error", err)
				return false, e.js.Fail(final, c.Job.ID, c.Token, domain.CodeOutputCheck, err.Error())
			}
			superseded, err := e.js.MarkEncoded(final, c.Job.ID, c.Token, res)
			if err != nil || superseded {
				if superseded {
					e.discard(c, log)
				}
				return false, err
			}
			log.Info("encoder.encoded")
			return true, nil
		})
		if !goOn {
			return
		}
		p := res.Probe
		c.Asset.State, c.Renditions = domain.StateEncoded, res.Renditions
		c.Asset.DurationMS, c.Asset.Width, c.Asset.Height, c.Asset.HasAudio = p.DurationMS, p.Width, p.Height, p.HasAudio
	}

	// A repack of a ready recording: viewers watch its current directory.
	wasReady := c.Asset.State == domain.StateReady
	streamDir, dir, rev, err := e.pack(jobCtx, c, prog, log)
	cause := context.Cause(jobCtx)
	stopRenew()
	e.conclude(ctx, c, prog, cause, err, domain.CodePackaging, log, func(final context.Context) (bool, error) {
		if err := e.f.PublishStream(streamDir, c.Asset.ID); err != nil {
			log.Error("encoder.publish_stream_failed", "error", err)
			return false, e.js.Fail(final, c.Job.ID, c.Token, domain.CodePackaging, err.Error())
		}
		log = log.With("stream_dir", dir)
		rr, err := e.js.Ready(final, c.Job.ID, c.Token, rev, dir)
		switch {
		case errors.Is(err, ErrLeaseLost):
			log.Warn("encoder.lease_lost")
			e.deleteStreamDir(c, dir, log)
			return false, nil
		case err != nil:
			// Ready may have committed: the directory may be the current one.
			// A reservation that stays pending is the sweep's.
			log.Error("encoder.ready_unconfirmed", "error", err)
			return false, nil
		case rr.DirGone:
			log.Warn("encoder.stream_dir_gone") // Ready gave the job back
			e.deleteStreamDir(c, dir, log)
			return false, nil
		case rr.Superseded && wasReady:
			e.deleteStreamDir(c, dir, log)
			return false, nil
		case rr.Superseded:
			e.discard(c, log)
			return false, nil
		}
		log.Info("encoder.ready")
		for _, old := range rr.Replaced { // the serve sweeps clean up what fails here
			// The recording viewers watched keeps its stream directories for
			// running sessions until the serve sweep's grace period ends.
			del := e.f.DeleteEncoded
			if old.ID == rr.PrevReady {
				del = e.f.DeleteRenditions
			}
			if err := del(old.ID); err != nil {
				log.Error("encoder.delete_replaced_failed", "replaced_id", old.ID, "error", err)
			}
			if err := e.f.DeleteOriginal(old.OriginalKey); err != nil {
				log.Error("encoder.delete_replaced_failed", "replaced_id", old.ID, "error", err)
			}
		}
		return false, nil
	})
}

// deleteStreamDir removes a published stream directory that Ready did not
// make current.
func (e *Encoder) deleteStreamDir(c *Claimed, dir string, log *slog.Logger) {
	log.Info("encoder.stream_dir_deleted")
	if err := e.f.DeleteStreamDir(c.Asset.ID, dir); err != nil {
		log.Error("encoder.delete_stream_dir_failed", "error", err)
	}
}

// discard deletes the output of an asset a newer upload superseded.
func (e *Encoder) discard(c *Claimed, log *slog.Logger) {
	log.Info("encoder.superseded_output_deleted")
	if err := e.f.DeleteEncoded(c.Asset.ID); err != nil {
		log.Error("encoder.delete_encoded_failed", "error", err)
	}
}

// conclude ends a step. A lost lease, a shutdown, a stall, a cancel or a
// failure (err; other errors get code fallback) ends the job and returns
// false. Otherwise it confirms the lease, which commit's unfenced file
// moves need, and runs commit on a fresh budget; commit says whether the
// job goes on.
func (e *Encoder) conclude(ctx context.Context, c *Claimed, prog *progress, cause, err error, fallback string,
	log *slog.Logger, commit func(final context.Context) (bool, error)) bool {
	// each group of writes that ends the job gets its own full budget
	budget := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), e.c.FinalWrite)
	}
	final, done := budget()
	defer func() { done() }()
	var serr error
	var f *failure
	goOn := false
	switch {
	case errors.Is(cause, errLost):
		log.Warn("encoder.lease_lost")
		return false
	case ctx.Err() != nil:
		log.Info("encoder.released")
		serr = e.js.Release(final, c.Job.ID, c.Token)
	case errors.Is(cause, errStalled):
		log.Warn("encoder.stalled")
		serr = e.js.Fail(final, c.Job.ID, c.Token, domain.CodeStalled, fmt.Sprintf("no progress for %s", e.c.Stall))
	case errors.Is(cause, errCancelRequested):
		log.Info("encoder.cancelled")
		serr = e.js.Cancel(final, c.Job.ID, c.Token)
	case errors.As(err, &f):
		log.Warn("encoder.failed", "code", f.code, "detail", f.detail)
		serr = e.js.Fail(final, c.Job.ID, c.Token, f.code, f.detail)
	case err != nil:
		log.Error("encoder.failed", "error", err)
		serr = e.js.Fail(final, c.Job.ID, c.Token, fallback, err.Error())
	default:
		// The file moves are not fenced by the lease: confirm it is still ours.
		stop, rerr := e.confirmLease(ctx, c, prog, log)
		done()
		final, done = budget() // the check may have taken up to the fence
		switch {
		case errors.Is(rerr, errStopping):
			log.Info("encoder.released")
			serr = e.js.Release(final, c.Job.ID, c.Token)
		case rerr != nil:
			log.Warn("encoder.lease_unconfirmed", "error", rerr)
			return false
		case stop:
			log.Info("encoder.cancelled")
			serr = e.js.Cancel(final, c.Job.ID, c.Token)
		default:
			goOn, serr = commit(final)
		}
	}
	if serr != nil {
		log.Error("encoder.store_failed", "error", serr)
		return false
	}
	return goOn
}

// haveEncoding reports whether the job only packages: the asset is
// encoded and every file packaging reads is in encoded/<id>. An encoded
// asset whose files are gone is encoded again.
func (e *Encoder) haveEncoding(c *Claimed, log *slog.Logger) bool {
	if (c.Asset.State != domain.StateEncoded && c.Asset.State != domain.StateReady) || len(c.Renditions) == 0 {
		return false
	}
	dir, err := e.f.EncodedPath(c.Asset.ID)
	if err != nil {
		return false
	}
	need := []string{}
	for _, r := range c.Renditions {
		need = append(need, "v"+r.Name+".mp4")
	}
	if c.Asset.HasAudio {
		need = append(need, domain.AudioFile)
	}
	for _, f := range need {
		if st, err := os.Stat(filepath.Join(dir, f)); err != nil || st.Size() == 0 {
			log.Warn("encoder.encoded_files_missing", "file", f)
			return false
		}
	}
	return true
}

// pack packages the encoding with the asset's subtitles into a new stream
// version, work/<attempt>/stream-<n>, and checks it. Files unchanged since
// the current version become hard links to it. It returns the stream, its
// directory name and the subtitles' revision it holds.
func (e *Encoder) pack(ctx context.Context, c *Claimed, prog *progress, log *slog.Logger) (string, string, int, error) {
	prog.packaging()
	subs, rev, err := e.js.Subtitles(ctx, c.Job.ID, c.Token)
	if err != nil {
		return "", "", 0, err
	}
	in, err := e.f.EncodedPath(c.Asset.ID)
	if err != nil {
		return "", "", 0, err
	}
	dir, err := e.f.NewWork(c.Job.ID, c.Token)
	if err != nil {
		return "", "", 0, err
	}
	rends := c.Renditions
	top := rends[0]
	for _, r := range rends {
		if r.Height > top.Height {
			top = r
		}
	}
	bad := func(code, why string) error { return &failure{code, why} }
	info, err := e.t.Output(ctx, filepath.Join(in, "v"+top.Name+".mp4"))
	if err != nil {
		if ctx.Err() != nil {
			return "", "", 0, ctx.Err()
		}
		return "", "", 0, bad(domain.CodePackaging, "v"+top.Name+".mp4: "+err.Error())
	}
	want := domain.StreamWant{Renditions: rends, HasAudio: c.Asset.HasAudio, VideoMS: info.DurationMS}
	if want.HasAudio {
		if want.AudioMS, err = e.t.Duration(ctx, filepath.Join(in, domain.AudioFile)); err != nil {
			if ctx.Err() != nil {
				return "", "", 0, ctx.Err()
			}
			return "", "", 0, bad(domain.CodePackaging, domain.AudioFile+": "+err.Error())
		}
	}
	if err := e.spaceForStream(in, rends, want.HasAudio); err != nil {
		return "", "", 0, err
	}
	// next to the stream, so the source files are not published with it
	var tracks []domain.TextTrack
	for _, sub := range subs {
		f := filepath.Join(dir, "sub-"+sub.Lang+".vtt")
		if err := os.WriteFile(f, []byte(sub.Body), 0o600); err != nil {
			return "", "", 0, err
		}
		tracks = append(tracks, domain.TextTrack{Lang: sub.Lang, File: f})
		want.Subtitles = append(want.Subtitles, domain.TextWant{Lang: sub.Lang, LastEndMS: sub.LastEndMS})
	}
	// reserved once the cheap checks pass: a reservation left pending is the sweep's
	name, current, err := e.js.ReserveStreamDir(ctx, c.Job.ID, c.Token)
	if err != nil {
		return "", "", 0, err
	}
	out := filepath.Join(dir, name)
	if err := os.Mkdir(out, 0o750); err != nil {
		return "", "", 0, err
	}
	args := domain.PackageArgs(domain.PackageInput{InDir: in, OutDir: out, Lang: e.c.AudioLang, Rungs: rends, HasAudio: want.HasAudio, Subtitles: tracks})
	stopWatch := e.watchGrowth(out, prog)
	tail, err := e.t.Package(ctx, args)
	stopWatch()
	if err != nil {
		if ctx.Err() != nil {
			return "", "", 0, ctx.Err()
		}
		return "", "", 0, bad(domain.CodePackaging, tail)
	}
	prog.touch()
	streams, err := domain.CheckStream(os.DirFS(out), want)
	var rej *domain.Rejection
	if errors.As(err, &rej) {
		return "", "", 0, bad(rej.Code, rej.Detail)
	}
	if err != nil {
		return "", "", 0, err
	}
	if err := e.probeSegments(ctx, dir, out, streams, rends); err != nil {
		return "", "", 0, err
	}
	if current != "" {
		saved, err := e.f.LinkUnchanged(ctx, out, c.Asset.ID, current, prog.touch)
		switch {
		case ctx.Err() != nil:
			return "", "", 0, ctx.Err()
		case err != nil: // the stream stays a full copy
			log.Warn("encoder.stream_link_failed", "current", current, "error", err)
		default:
			log.Info("encoder.stream_linked", "stream_dir", name, "current", current, "saved_bytes", saved)
		}
	}
	return out, name, rev, nil
}

// watchGrowth marks progress while the packager writes into dir: a long
// show on a slow disk takes minutes, and Shaka Packager reports nothing
// meanwhile. A packager that writes nothing still trips the stall
// watchdog. The returned func stops watching.
func (e *Encoder) watchGrowth(dir string, prog *progress) func() {
	every := min(e.c.Stall/5, 5*time.Second)
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(every)
		defer t.Stop()
		var last int64
		for {
			select {
			case <-done:
				return
			case <-t.C:
			}
			var size int64
			_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					if info, err := d.Info(); err == nil {
						size += info.Size()
					}
				}
				return nil
			})
			if size > last {
				last = size
				prog.touch()
			}
		}
	}()
	return func() { close(done); <-stopped }
}

// spaceForStream refuses packaging when the segments, about as large as
// the files they come from, would eat into the reserve.
func (e *Encoder) spaceForStream(in string, rends []domain.Rendition, audio bool) error {
	files := make([]string, 0, len(rends)+1)
	for _, r := range rends {
		files = append(files, "v"+r.Name+".mp4")
	}
	if audio {
		files = append(files, domain.AudioFile)
	}
	need := e.c.ReserveBytes
	for _, f := range files {
		st, err := os.Stat(filepath.Join(in, f))
		if err != nil {
			return &failure{domain.CodePackaging, f + ": " + err.Error()}
		}
		need += st.Size()
	}
	free, err := e.f.Free()
	if err != nil {
		return err
	}
	if free < need {
		return &failure{domain.CodeNoSpace, fmt.Sprintf("need %.1f GB, free %.1f GB", gb(need), gb(free))}
	}
	return nil
}

// probeSegments reads each stream's init with its first and with its last
// segment, joined into one file, as a player would.
func (e *Encoder) probeSegments(ctx context.Context, dir, out string, streams []domain.StreamFiles, rends []domain.Rendition) error {
	size := map[string]domain.Rendition{}
	for _, r := range rends {
		size["v"+r.Name] = r
	}
	for _, s := range streams {
		for _, seg := range []string{s.First, s.Last} {
			joined := filepath.Join(dir, s.Name+".mp4")
			if err := joinFiles(joined, filepath.Join(out, s.Init), filepath.Join(out, seg)); err != nil {
				return err
			}
			what := s.Init + " + " + seg
			r, video := size[s.Name]
			var err error
			if video {
				var info OutputInfo
				if info, err = e.t.Output(ctx, joined); err == nil && (info.Width != r.Width || info.Height != r.Height) {
					return &failure{domain.CodeStreamCheck, fmt.Sprintf("%s: %dx%d, want %dx%d", what, info.Width, info.Height, r.Width, r.Height)}
				}
			} else {
				_, err = e.t.Duration(ctx, joined)
			}
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return &failure{domain.CodeStreamCheck, what + ": " + err.Error()}
			}
		}
	}
	return nil
}

// joinFiles writes the files' bytes one after another to dst.
func joinFiles(dst string, srcs ...string) (err error) {
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
	}()
	for _, src := range srcs {
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		_ = in.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// confirmLease renews the lease once more before the output is published,
// retrying a failing store until the fence: a blip costs seconds, not a
// re-encode.
func (e *Encoder) confirmLease(ctx context.Context, c *Claimed, prog *progress, log *slog.Logger) (bool, error) {
	bg := context.WithoutCancel(ctx)
	wait := e.c.Poll
	for {
		frac, eta := prog.get()
		call, done := context.WithTimeout(bg, e.c.Renew)
		stop, err := e.js.Renew(call, c.Job.ID, c.Token, frac, eta, e.c.Lease)
		done()
		if err == nil {
			return stop, nil
		}
		if _, conf := prog.since(); errors.Is(err, ErrLeaseLost) || conf+wait >= e.fence() {
			return false, err
		}
		log.Warn("encoder.confirm_failed", "error", err)
		select {
		case <-ctx.Done():
			return false, errStopping
		case <-time.After(wait):
		}
		wait = min(2*wait, e.c.Renew)
	}
}

// fence is how long after the last confirmed renewal the encoder gives
// the job up: early enough that it stops before another encoder may
// claim the expired lease.
func (e *Encoder) fence() time.Duration {
	return e.c.Lease - max(2*e.c.Renew, e.c.Lease/4)
}

func (e *Encoder) renew(ctx context.Context, cancel context.CancelCauseFunc, c *Claimed, prog *progress, log *slog.Logger) {
	t := time.NewTicker(e.c.Renew)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if moved, _ := prog.since(); moved >= e.c.Stall {
			cancel(errStalled)
			return
		}
		frac, eta := prog.get()
		call, done := context.WithTimeout(ctx, e.c.Renew)
		stop, err := e.js.Renew(call, c.Job.ID, c.Token, frac, eta, e.c.Lease)
		done()
		switch {
		case errors.Is(err, ErrLeaseLost):
			cancel(errLost)
			return
		case err != nil:
			if ctx.Err() != nil {
				return
			}
			if _, conf := prog.since(); conf >= e.fence() {
				log.Error("encoder.renew_failed_giving_up", "error", err)
				cancel(errLost)
				return
			}
			log.Warn("encoder.renew_failed", "error", err) // the lease outlasts a few misses
		default:
			prog.confirm()
			if stop {
				cancel(errCancelRequested)
				return
			}
		}
	}
}

// encode runs one attempt in its work directory.
func (e *Encoder) encode(ctx context.Context, c *Claimed, prog *progress) (EncodeResult, string, error) {
	dir, err := e.f.NewWork(c.Job.ID, c.Token)
	if err != nil {
		return EncodeResult{}, "", err
	}
	src, err := e.f.OriginalPath(c.Asset.OriginalKey)
	if err != nil {
		return EncodeResult{}, dir, err
	}
	p, err := e.t.Probe(ctx, src)
	var rej *domain.Rejection
	if errors.As(err, &rej) {
		return EncodeResult{}, dir, &failure{rej.Code, rej.Detail}
	}
	if err != nil {
		return EncodeResult{}, dir, err
	}
	prog.touch()
	if err := p.Validate(); errors.As(err, &rej) {
		return EncodeResult{}, dir, &failure{rej.Code, rej.Detail}
	}
	rungs := domain.Ladder(p.Width, p.Height)
	need := 2*domain.EstimateBytes(p.DurationMS, rungs, p.HasAudio) + e.c.ReserveBytes
	free, err := e.f.Free()
	if err != nil {
		return EncodeResult{}, dir, err
	}
	if free < need {
		return EncodeResult{}, dir, &failure{domain.CodeNoSpace, fmt.Sprintf("need %.1f GB, free %.1f GB", gb(need), gb(free))}
	}
	prog.mu.Lock()
	prog.total = p.DurationMS
	prog.mu.Unlock()
	in := domain.EncodeInput{Src: src, OutDir: dir, Preset: e.c.Preset, AudioLang: e.c.AudioLang, Probe: p, Rungs: rungs}
	if tail, err := e.t.Run(ctx, domain.EncodeArgs(in), prog.set); err != nil {
		if ctx.Err() != nil {
			return EncodeResult{}, dir, ctx.Err()
		}
		return EncodeResult{}, dir, &failure{domain.CodeFFmpeg, tail}
	}
	prog.touch()
	if tail, err := e.t.Run(ctx, domain.ThumbArgs(src, filepath.Join(dir, domain.ThumbFile), p), nil); err != nil {
		if ctx.Err() != nil {
			return EncodeResult{}, dir, ctx.Err()
		}
		return EncodeResult{}, dir, &failure{domain.CodeFFmpeg, tail}
	}
	rends, err := e.check(ctx, dir, p, rungs)
	if err != nil {
		return EncodeResult{}, dir, err
	}
	return EncodeResult{Probe: p, Renditions: rends}, dir, nil
}

// check reads every output and refuses incomplete or wrong ones.
func (e *Encoder) check(ctx context.Context, dir string, p domain.Probe, rungs []domain.Rung) ([]domain.Rendition, error) {
	bad := func(f, why string) error { return &failure{domain.CodeOutputCheck, f + ": " + why} }
	want := float64(p.Width) / float64(p.Height)
	length := p.VideoMS // the picture's: audio may run on past it
	if length == 0 {
		length = p.DurationMS
	}
	var out []domain.Rendition
	for _, r := range rungs {
		f := domain.RungFile(r)
		info, err := e.t.Output(ctx, filepath.Join(dir, f))
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, bad(f, err.Error())
		}
		switch {
		case info.Width <= 0 || info.Height <= 0 || info.Width > r.BoxW || info.Height > r.BoxH:
			return nil, bad(f, fmt.Sprintf("%dx%d does not fit %dx%d", info.Width, info.Height, r.BoxW, r.BoxH))
		case math.Abs(float64(info.Width)/float64(info.Height)-want)/want > 0.02:
			return nil, bad(f, fmt.Sprintf("%dx%d has not the source's shape %dx%d", info.Width, info.Height, p.Width, p.Height))
		case info.DurationMS < length-1000 || info.DurationMS > length+1000:
			return nil, bad(f, fmt.Sprintf("lasts %d ms, the source's picture %d ms", info.DurationMS, length))
		}
		out = append(out, domain.Rendition{Name: r.Name, Width: info.Width, Height: info.Height, BitrateK: r.BitrateK})
	}
	files := []string{domain.ThumbFile}
	if p.HasAudio {
		files = append(files, domain.AudioFile)
	}
	for _, f := range files {
		if st, err := os.Stat(filepath.Join(dir, f)); err != nil || st.Size() == 0 {
			return nil, bad(f, "missing or empty")
		}
	}
	return out, nil
}

func gb(b int64) float64 { return float64(b) / (1 << 30) }
