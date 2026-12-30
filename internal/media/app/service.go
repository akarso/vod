package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/akarso/vod/internal/media/domain"
)

// Repository stores assets.
// HeldDir is a stream directory kept for running sessions; the sweep may
// delete it from From on.
type HeldDir struct {
	AssetID, Dir string
	From         time.Time
}

type Repository interface {
	// Insert stores a in one transaction with the AssetUploaded event and
	// supersedes the title's earlier assets, returning them. When an
	// asset with a.UploadID exists already it changes nothing and
	// reports inserted=false.
	Insert(ctx context.Context, a domain.Asset) (inserted bool, superseded []domain.Asset, err error)
	// InsertCopy is Insert, and copies subtitlesFrom's subtitles to a in
	// the same transaction.
	InsertCopy(ctx context.Context, a domain.Asset, subtitlesFrom string) (inserted bool, superseded []domain.Asset, err error)
	// TitleBySlug is the id of the title with slug, or "".
	TitleBySlug(ctx context.Context, slug string) (string, error)
	// PlayingTitles are the titles with a ready recording, by slug.
	PlayingTitles(ctx context.Context) ([]TitleRef, error)
	// Current is the title's newest asset that is not superseded, or nil.
	Current(ctx context.Context, titleID string) (*domain.Asset, error)
	// Playing is the title's ready asset (the one viewers watch), or nil.
	Playing(ctx context.Context, titleID string) (*domain.Asset, error)
	// KnownKeys reports which of keys belong to an asset that is not
	// superseded.
	KnownKeys(ctx context.Context, keys []string) (map[string]bool, error)
	// SavedSize is the size of the asset stored from upload uploadID, if any.
	SavedSize(ctx context.Context, uploadID string) (size int64, ok bool, err error)

	// LatestJob is the asset's newest encoding job, or nil.
	LatestJob(ctx context.Context, assetID string) (*domain.Job, error)
	// RequestCancel cancels a queued job at once and asks the encoder to
	// stop a running one. Without an active job it does nothing.
	RequestCancel(ctx context.Context, assetID string) error
	// Retry queues a new job when the latest one failed or was cancelled
	// and the asset is uploaded, encoded or ready (a repack), or when an
	// encoded asset's job succeeded without packaging it; otherwise
	// domain.ErrJobState.
	Retry(ctx context.Context, assetID, by string) error
	// EncoderSeen is the last heartbeat of any encoder (zero: never).
	EncoderSeen(ctx context.Context) (time.Time, error)
	// AssetStates reports the state of each of ids that exists.
	AssetStates(ctx context.Context, ids []string) (map[string]domain.AssetState, error)
	// Renditions are the asset's encoded rungs, largest first.
	Renditions(ctx context.Context, assetID string) ([]domain.Rendition, error)

	// SetSubtitle stores (or replaces) an asset's subtitles in lang, and
	// queues a repack of a ready asset; a superseded or unknown asset is
	// domain.ErrJobState. DeleteSubtitle and CopySubtitles likewise.
	// live: the change was made to the ready recording, and the repack
	// that carries it to viewers is queued or running.
	SetSubtitle(ctx context.Context, assetID, lang string, p domain.ParsedSubtitles, by string) (live bool, err error)
	DeleteSubtitle(ctx context.Context, assetID, lang string) (live bool, err error)
	// CopySubtitles copies every language from the newest older asset of
	// the title that has subtitles, and reports how many (0: none).
	CopySubtitles(ctx context.Context, toAssetID, by string) (n int, live bool, err error)
	// Subtitles lists an asset's subtitles by language.
	Subtitles(ctx context.Context, assetID string) ([]domain.SubtitleInfo, error)
	// HasOlderSubtitles: an older asset of the title has subtitles to copy.
	HasOlderSubtitles(ctx context.Context, assetID string) (bool, error)
	// HeldStreamDirs lists the stream directories kept for running
	// sessions (retired ones, and those of superseded recordings) with
	// when the sweep may delete them: their date + deleteAfter.
	HeldStreamDirs(ctx context.Context, deleteAfter time.Duration) ([]HeldDir, error)
}

// TitleRef names a title.
type TitleRef struct{ ID, Slug string }

// StoredFile is one file in Storage.
type StoredFile struct {
	Key     string
	ModTime time.Time
}

// Storage keeps originals under keys like "originals/<upload_id>.<ext>".
type Storage interface {
	// Adopt moves the finished upload at srcPath to key. When srcPath is
	// gone and key exists, it was adopted already and Adopt returns nil.
	Adopt(ctx context.Context, srcPath, key string) error
	// Link makes dstKey a hard link of srcKey, with the current time.
	Link(ctx context.Context, srcKey, dstKey string) error
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string) ([]StoredFile, error)
	// DeleteEncoded removes an asset's encoding; a missing one is not an error.
	DeleteEncoded(assetID string) error
	// EncodedDirs lists encoded/ (Key: the asset id).
	EncodedDirs(ctx context.Context) ([]StoredFile, error)
}

// Titles answers whether a title exists.
type Titles interface {
	Exists(ctx context.Context, titleID string) (bool, error)
}

// FreeSpace reports the free bytes where uploads are stored.
type FreeSpace func(ctx context.Context) (int64, error)

// OrphanAge is how old an original without an asset row must be before
// the sweep deletes it.
const OrphanAge = 24 * time.Hour

// Service accepts recordings uploaded in the admin panel.
type Service struct {
	repo   Repository
	st     Storage
	titles Titles
	free   FreeSpace
	limits domain.Limits
	now    func() time.Time
	log    *slog.Logger
	langs  []string // subtitle languages: the site's locales the packager knows
}

// ErrSubtitleLang: subtitles in a language the site does not offer, or
// one the packager cannot label (see domain.SubtitleLangKnown).
var ErrSubtitleLang = errors.New("media: subtitle language not offered")

// WithSubtitleLangs sets the languages subtitles may be in: the theme's
// locales the packager knows. Others are left out, since their track would
// be mislabelled and fail the stream check.
func (s *Service) WithSubtitleLangs(langs []string) *Service {
	s.langs = nil
	for _, l := range langs {
		if domain.SubtitleLangKnown(l) && !slices.Contains(s.langs, l) {
			s.langs = append(s.langs, l)
		}
	}
	return s
}

// SubtitleLangs is the languages subtitles may be uploaded in.
func (s *Service) SubtitleLangs() []string { return slices.Clone(s.langs) }

// NewService builds the service. A nil st disables uploads.
func NewService(repo Repository, st Storage, titles Titles, free FreeSpace, l domain.Limits, now func() time.Time) *Service {
	return &Service{repo: repo, st: st, titles: titles, free: free, limits: l, now: now, log: slog.Default()}
}

// Enabled reports whether uploads are configured.
func (s *Service) Enabled() bool { return s.st != nil }

// BeforeCreate decides whether an upload may start.
func (s *Service) BeforeCreate(ctx context.Context, titleID, filename string, size int64) error {
	if !s.Enabled() {
		return domain.ErrUploadsDisabled
	}
	ok, err := s.titles.Exists(ctx, titleID)
	if err != nil {
		return fmt.Errorf("media: title lookup: %w", err)
	}
	if !ok {
		return domain.ErrUnknownTitle
	}
	free, err := s.free(ctx)
	if err != nil {
		return fmt.Errorf("media: free space: %w", err)
	}
	_, err = domain.CheckUpload(filename, size, free, s.limits)
	return err
}

// FinishInput describes a finished upload. TitleID, Filename and By come
// from what the server stored when the upload was created.
type FinishInput struct {
	UploadID string
	TitleID  string
	Filename string
	SrcPath  string
	By       string
	Size     int64
}

// Finish stores a finished upload as the title's recording. It is safe to
// repeat: a second call for the same upload changes nothing.
func (s *Service) Finish(ctx context.Context, in FinishInput) error {
	if !s.Enabled() {
		return domain.ErrUploadsDisabled
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(in.Filename), "."))
	key := domain.OriginalKey(in.UploadID, ext)
	if err := s.st.Adopt(ctx, in.SrcPath, key); err != nil {
		return fmt.Errorf("media: adopt upload: %w", err)
	}
	a := domain.Asset{
		ID:           uuid.NewString(),
		TitleID:      in.TitleID,
		State:        domain.StateUploaded,
		OriginalKey:  key,
		OriginalName: in.Filename,
		SizeBytes:    in.Size,
		UploadID:     in.UploadID,
		UploadedBy:   in.By,
		CreatedAt:    s.now(),
	}
	inserted, superseded, err := s.repo.Insert(ctx, a)
	if err != nil {
		// The original stays; the sweep removes it if no retry claims it.
		return fmt.Errorf("media: insert asset: %w", err)
	}
	if inserted {
		s.dropSuperseded(ctx, superseded)
	}
	return nil
}

// dropSuperseded deletes the files of assets a new one replaced. What
// fails here the sweeps remove later.
func (s *Service) dropSuperseded(ctx context.Context, superseded []domain.Asset) {
	for _, old := range superseded {
		if err := s.st.Delete(ctx, old.OriginalKey); err != nil {
			s.log.Error("media.superseded_delete_failed", "asset_id", old.ID, "key", old.OriginalKey, "err", err)
		}
		if err := s.st.DeleteEncoded(old.ID); err != nil {
			s.log.Error("media.superseded_delete_failed", "asset_id", old.ID, "key", "encoded", "err", err)
		}
	}
}

var (
	// ErrNothingPlaying: the title has no ready recording to re-encode.
	ErrNothingPlaying = errors.New("media: title has no ready recording")
	// ErrBusy: a newer recording of the title is still being processed.
	ErrBusy = errors.New("media: a newer recording is still processing")
)

// Reencode processes the recording viewers watch again from its original,
// as a new recording (a hard link of the same file, with its subtitles).
// The watched one plays until the new one is ready. A newer upload still
// being processed is left alone: ErrBusy.
func (s *Service) Reencode(ctx context.Context, titleID string) (domain.Asset, error) {
	if !s.Enabled() {
		return domain.Asset{}, domain.ErrUploadsDisabled
	}
	src, err := s.repo.Playing(ctx, titleID)
	if err != nil {
		return domain.Asset{}, err
	}
	if src == nil {
		return domain.Asset{}, ErrNothingPlaying
	}
	cur, err := s.repo.Current(ctx, titleID)
	if err != nil {
		return domain.Asset{}, err
	}
	if cur != nil && cur.ID != src.ID {
		j, err := s.repo.LatestJob(ctx, cur.ID)
		if err != nil {
			return domain.Asset{}, err
		}
		if j != nil && j.Active() {
			return domain.Asset{}, ErrBusy
		}
	}
	up := uuid.NewString()
	a := domain.Asset{
		ID: uuid.NewString(), TitleID: titleID, State: domain.StateUploaded,
		OriginalKey:  domain.OriginalKey(up, strings.TrimPrefix(path.Ext(src.OriginalKey), ".")),
		OriginalName: src.OriginalName, SizeBytes: src.SizeBytes, UploadID: up, CreatedAt: s.now(),
	}
	if err := s.st.Link(ctx, src.OriginalKey, a.OriginalKey); err != nil {
		return domain.Asset{}, fmt.Errorf("media: link original: %w", err)
	}
	_, superseded, err := s.repo.InsertCopy(ctx, a, src.ID)
	if err != nil {
		if derr := s.st.Delete(ctx, a.OriginalKey); derr != nil {
			s.log.Error("media.reencode_link_delete_failed", "key", a.OriginalKey, "err", derr)
		}
		return domain.Asset{}, fmt.Errorf("media: insert asset: %w", err)
	}
	s.dropSuperseded(ctx, superseded)
	return a, nil
}

// TitleBySlug is the id of the title with slug, or "".
func (s *Service) TitleBySlug(ctx context.Context, slug string) (string, error) {
	return s.repo.TitleBySlug(ctx, slug)
}

// PlayingTitles are the titles with a ready recording, by slug.
func (s *Service) PlayingTitles(ctx context.Context) ([]TitleRef, error) {
	return s.repo.PlayingTitles(ctx)
}

// Current is the title's current recording, or nil.
func (s *Service) Current(ctx context.Context, titleID string) (*domain.Asset, error) {
	return s.repo.Current(ctx, titleID)
}

// SavedSize reports whether upload uploadID was stored, and its size.
func (s *Service) SavedSize(ctx context.Context, uploadID string) (int64, bool, error) {
	return s.repo.SavedSize(ctx, uploadID)
}

// SweepOriginals deletes originals older than OrphanAge that no asset
// still in use names (none, or a superseded one).
func (s *Service) SweepOriginals(ctx context.Context) (int, error) {
	if !s.Enabled() {
		return 0, nil
	}
	files, err := s.st.List(ctx, "originals/")
	if err != nil {
		return 0, fmt.Errorf("media: list originals: %w", err)
	}
	cutoff := s.now().Add(-OrphanAge)
	var old []string
	for _, f := range files {
		if !f.ModTime.After(cutoff) {
			old = append(old, f.Key)
		}
	}
	if len(old) == 0 {
		return 0, nil
	}
	known, err := s.repo.KnownKeys(ctx, old)
	if err != nil {
		return 0, fmt.Errorf("media: known keys: %w", err)
	}
	deleted := 0
	for _, k := range old {
		if known[k] {
			continue
		}
		if err := s.st.Delete(ctx, k); err != nil {
			return deleted, fmt.Errorf("media: delete orphan %s: %w", k, err)
		}
		deleted++
	}
	return deleted, nil
}

// SweepEncoded deletes encodings older than OrphanAge whose asset is gone
// or superseded (a finish that crashed between commit and delete, or an
// encoder that published for an asset superseded meanwhile).
func (s *Service) SweepEncoded(ctx context.Context) (int, error) {
	if !s.Enabled() {
		return 0, nil
	}
	dirs, err := s.st.EncodedDirs(ctx)
	if err != nil {
		return 0, fmt.Errorf("media: list encoded: %w", err)
	}
	cutoff := s.now().Add(-OrphanAge)
	var old []string
	for _, d := range dirs {
		if !d.ModTime.After(cutoff) {
			old = append(old, d.Key)
		}
	}
	if len(old) == 0 {
		return 0, nil
	}
	states, err := s.repo.AssetStates(ctx, old)
	if err != nil {
		return 0, fmt.Errorf("media: asset states: %w", err)
	}
	deleted := 0
	for _, id := range old {
		if st, ok := states[id]; ok && st != domain.StateSuperseded {
			continue
		}
		if err := s.st.DeleteEncoded(id); err != nil {
			return deleted, fmt.Errorf("media: delete encoding %s: %w", id, err)
		}
		deleted++
	}
	return deleted, nil
}

// Encoder liveness, as the panel sees it: a job waiting longer than
// queuedTooLong while no encoder beat within beatTooOld.
const (
	queuedTooLong = 2 * time.Minute
	beatTooOld    = 30 * time.Second
)

// RecordingStatus is the title's current recording and its processing.
type RecordingStatus struct {
	Asset       *domain.Asset // nil: no recording
	Job         *domain.Job   // its latest job, nil when none
	Renditions  []domain.Rendition
	EncoderDown bool // a job waits and no encoder is alive
	// Playing is the title's ready recording, the one viewers watch; it
	// differs from Asset while a newer upload is processed (or failed).
	Playing *domain.Asset

	Subtitles []domain.SubtitleInfo // of Asset
	CanCopy   bool                  // Asset has none, an older recording has some
	// PlayingSubtitles and CanCopyPlaying: the same for Playing, when it
	// is not Asset.
	PlayingSubtitles []domain.SubtitleInfo
	CanCopyPlaying   bool
}

// Status describes the title's current recording.
func (s *Service) Status(ctx context.Context, titleID string) (RecordingStatus, error) {
	a, err := s.repo.Current(ctx, titleID)
	if err != nil || a == nil {
		return RecordingStatus{}, err
	}
	rs := RecordingStatus{Asset: a}
	if rs.Job, err = s.repo.LatestJob(ctx, a.ID); err != nil {
		return RecordingStatus{}, err
	}
	if a.State == domain.StateEncoded || a.State == domain.StateReady {
		if rs.Renditions, err = s.repo.Renditions(ctx, a.ID); err != nil {
			return RecordingStatus{}, err
		}
	}
	if rs.Playing, err = s.repo.Playing(ctx, titleID); err != nil {
		return RecordingStatus{}, err
	}
	if rs.Subtitles, rs.CanCopy, err = s.subtitlesOf(ctx, a.ID); err != nil {
		return RecordingStatus{}, err
	}
	if p := rs.Playing; p != nil && p.ID != a.ID {
		if rs.PlayingSubtitles, rs.CanCopyPlaying, err = s.subtitlesOf(ctx, p.ID); err != nil {
			return RecordingStatus{}, err
		}
	}
	// Only encoders requeue an expired lease: with none running, a job
	// stays "running" for good.
	if rs.Job != nil && rs.Job.State == domain.JobRunning && !rs.Job.LeaseUntil.IsZero() {
		rs.EncoderDown = s.now().Sub(rs.Job.LeaseUntil) > beatTooOld
	}
	if rs.Job != nil && rs.Job.State == domain.JobQueued && s.now().Sub(rs.Job.CreatedAt) > queuedTooLong {
		seen, err := s.repo.EncoderSeen(ctx)
		if err != nil {
			return RecordingStatus{}, err
		}
		rs.EncoderDown = s.now().Sub(seen) > beatTooOld
	}
	return rs, nil
}

// CancelJob stops the processing of the title's current recording.
func (s *Service) CancelJob(ctx context.Context, titleID string) error {
	a, err := s.repo.Current(ctx, titleID)
	if err != nil || a == nil {
		return err
	}
	return s.repo.RequestCancel(ctx, a.ID)
}

// RetryJob processes the title's current recording again after a failure
// or a cancel.
func (s *Service) RetryJob(ctx context.Context, titleID, by string) error {
	a, err := s.repo.Current(ctx, titleID)
	if err != nil {
		return err
	}
	if a == nil {
		return domain.ErrJobState
	}
	return s.repo.Retry(ctx, a.ID, by)
}

func (s *Service) subtitlesOf(ctx context.Context, assetID string) ([]domain.SubtitleInfo, bool, error) {
	subs, err := s.repo.Subtitles(ctx, assetID)
	if err != nil || len(subs) > 0 {
		return subs, false, err
	}
	can, err := s.repo.HasOlderSubtitles(ctx, assetID)
	return nil, can, err
}

// editable is assetID when its subtitles may change: it is the title's
// newest recording or the one viewers watch. Otherwise domain.ErrJobState.
func (s *Service) editable(ctx context.Context, titleID, assetID string) (*domain.Asset, error) {
	cur, err := s.repo.Current(ctx, titleID)
	if err != nil {
		return nil, err
	}
	if cur != nil && cur.ID == assetID {
		return cur, nil
	}
	p, err := s.repo.Playing(ctx, titleID)
	if err != nil {
		return nil, err
	}
	if p != nil && p.ID == assetID {
		return p, nil
	}
	return nil, domain.ErrJobState
}

// UploadSubtitles stores a subtitle file for one of the title's editable
// recordings. A refused file is a *domain.SubtitleError.
func (s *Service) UploadSubtitles(ctx context.Context, titleID, assetID, lang string, data []byte, by string) (live bool, err error) {
	if !slices.Contains(s.langs, lang) {
		return false, ErrSubtitleLang
	}
	a, err := s.editable(ctx, titleID, assetID)
	if err != nil {
		return false, err
	}
	p, err := domain.ParseSubtitles(data)
	if err != nil {
		return false, err
	}
	if err := p.Fits(a.DurationMS); err != nil {
		return false, err
	}
	return s.repo.SetSubtitle(ctx, a.ID, lang, p, by)
}

// DeleteSubtitles removes a recording's subtitles in lang.
func (s *Service) DeleteSubtitles(ctx context.Context, titleID, assetID, lang string) (live bool, err error) {
	a, err := s.editable(ctx, titleID, assetID)
	if err != nil {
		return false, err
	}
	return s.repo.DeleteSubtitle(ctx, a.ID, lang)
}

// CopySubtitles copies the subtitles of the title's newest older recording
// that has some; with none, domain.ErrJobState.
func (s *Service) CopySubtitles(ctx context.Context, titleID, assetID, by string) (live bool, err error) {
	a, err := s.editable(ctx, titleID, assetID)
	if err != nil {
		return false, err
	}
	n, live, err := s.repo.CopySubtitles(ctx, a.ID, by)
	if err == nil && n == 0 {
		return false, domain.ErrJobState
	}
	return live, err
}
