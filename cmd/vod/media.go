package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	catalogadmin "github.com/akarso/vod/internal/catalog/adapters/adminweb"
	mediafiles "github.com/akarso/vod/internal/media/adapters/files"
	mediapg "github.com/akarso/vod/internal/media/adapters/postgres"
	"github.com/akarso/vod/internal/media/adapters/recordingweb"
	"github.com/akarso/vod/internal/media/adapters/uploadweb"
	mediaapp "github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/eventbus"
)

// uploadsMaxAge: an upload in progress untouched this long is given up.
const uploadsMaxAge = 7 * 24 * time.Hour

// media is the recordings module as serve wires it. uploads is nil when
// storage_dir is not set (the panel then says uploads are off).
type media struct {
	svc        *mediaapp.Service
	uploads    *uploadweb.Uploads
	recordings *recordingweb.Web
	dir        string
}

// checkStorageDir: originals must never be under media_dir, which nginx
// serves. Symlinks are resolved; storage_dir may not exist yet.
func checkStorageDir(cfg config.Config) error {
	if cfg.StorageDir == "" || cfg.MediaDir == "" {
		return nil
	}
	s, err1 := realPath(cfg.StorageDir)
	m, err2 := realPath(cfg.MediaDir)
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	rel, err := filepath.Rel(m, s)
	if err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))) {
		return fmt.Errorf("storage_dir %s is inside media_dir %s, which is served publicly; put recordings elsewhere", cfg.StorageDir, cfg.MediaDir)
	}
	return nil
}

// realPath resolves symlinks in the longest existing prefix of p.
func realPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	rest := ""
	for dir := abs; ; dir = filepath.Dir(dir) {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest), nil
		}
		if dir == filepath.Dir(dir) {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// langs are the site's locales: the languages subtitles may be in.
func newMedia(cfg config.Config, pool *pgxpool.Pool, bus *eventbus.Bus, sameOrigin func(http.Handler) http.Handler, langs []string, log *slog.Logger) (media, error) {
	if err := checkStorageDir(cfg); err != nil {
		return media{}, err
	}
	limits := domain.Limits{MaxBytes: int64(cfg.UploadMaxGB) << 30, ReserveBytes: int64(cfg.UploadReserveGB) << 30}
	var st mediaapp.Storage
	var files *mediafiles.Storage
	if cfg.StorageDir != "" {
		s, err := mediafiles.NewStorage(cfg.StorageDir)
		if err != nil {
			return media{}, err
		}
		st, files = s, s
	}
	free := freeForUploads(cfg.StorageDir)
	svc := mediaapp.NewService(mediapg.NewRepo(pool, bus, time.Now), st, mediapg.NewTitles(pool), free, limits, time.Now).
		WithSubtitleLangs(langs).WithGrace(cfg.StreamGrace, cfg.StreamTTL).WithLog(log)
	if no := unsupportedSubtitleLangs(langs); len(no) > 0 {
		log.Warn("media.subtitle_langs_unsupported", "langs", no, "supported", svc.SubtitleLangs())
	}
	m := media{svc: svc}
	if st == nil {
		return m, nil
	}
	m.dir = filepath.Join(cfg.StorageDir, mediafiles.UploadsDir)
	u, err := uploadweb.New(uploadweb.Deps{Service: svc, UploadsDir: m.dir, MaxBytes: limits.MaxBytes, BaseURL: cfg.BaseURL, SameOrigin: sameOrigin, Log: log})
	if err != nil {
		return media{}, err
	}
	m.uploads = u
	m.recordings = recordingweb.New(recordingweb.Deps{Service: svc, SameOrigin: sameOrigin, Thumb: files.ThumbPath, Log: log})
	return m, nil
}

// freeForUploads is the free space in storage_dir minus what uploads in
// progress will still write there.
func freeForUploads(storageDir string) mediaapp.FreeSpace {
	return func(context.Context) (int64, error) {
		free, err := mediafiles.FreeBytes(storageDir)
		if err != nil {
			return 0, err
		}
		pending, err := mediafiles.PendingBytes(filepath.Join(storageDir, mediafiles.UploadsDir), time.Now())
		if err != nil {
			return 0, err
		}
		return free - pending, nil
	}
}

// unsupportedSubtitleLangs are the site's locales subtitles cannot be in.
func unsupportedSubtitleLangs(langs []string) []string {
	var out []string
	for _, l := range langs {
		if !domain.SubtitleLangKnown(l) {
			out = append(out, l)
		}
	}
	return out
}

// recording builds the title form's "Recording" section.
func (m media) recording(cfg config.Config, locale string) func(context.Context, string) (catalogadmin.RecordingVM, error) {
	exts := domain.VideoExtensions()
	for i, e := range exts {
		exts[i] = "." + e
	}
	accept := strings.Join(exts, ",")
	return func(ctx context.Context, titleID string) (catalogadmin.RecordingVM, error) {
		vm := catalogadmin.RecordingVM{Enabled: m.svc.Enabled(), Accept: accept, ChunkBytes: int64(cfg.UploadChunkMB) << 20}
		rs, err := m.svc.Status(ctx, titleID)
		if err != nil || rs.Asset == nil {
			return vm, err
		}
		a := rs.Asset
		vm.Has, vm.Name, vm.Size = true, a.OriginalName, humanSize(a.SizeBytes, locale)
		vm.UploadedAt = a.CreatedAt.Local().Format("2006-01-02 15:04")
		v := recordingweb.Describe(rs)
		vm.Status, vm.Pct, vm.ETA, vm.Duration, vm.Qualities = v.Status, v.Pct, v.ETA, v.Duration, v.Qualities
		vm.ErrorCode, vm.ErrorDetail, vm.ThumbURL = v.ErrorCode, v.ErrorDetail, v.ThumbURL
		vm.CanCancel, vm.CanRetry, vm.UploadOther, vm.EncoderDown = v.CanCancel, v.CanRetry, v.UploadOther, v.EncoderDown
		vm.PlayingSince, vm.RepackFailed = v.PlayingSince, v.RepackFailed
		fillSubtitles(&vm, rs, m.svc.SubtitleLangs())
		return vm, nil
	}
}

// fillSubtitles adds the subtitle blocks: the current recording's, and the
// watched one's while a newer recording is processed.
func fillSubtitles(vm *catalogadmin.RecordingVM, rs mediaapp.RecordingStatus, langs []string) {
	vm.SubtitleLangs = langs
	playingID := ""
	if rs.Playing != nil && rs.Playing.ID != rs.Asset.ID {
		playingID = rs.Playing.ID
	}
	block := func(id string, playing bool, subs []domain.SubtitleInfo, canCopy bool) catalogadmin.SubtitlesVM {
		b := catalogadmin.SubtitlesVM{AssetID: id, Playing: playing, CanCopy: canCopy}
		for _, s := range subs {
			from := playingID != "" && s.CopiedFrom == playingID
			b.List = append(b.List, catalogadmin.SubtitleVM{Lang: s.Lang, Cues: s.Cues, UpdatedAt: s.UpdatedAt.Local().Format("2006-01-02 15:04"), FromPlaying: from, Behind: from && s.Behind})
		}
		return b
	}
	cur := block(rs.Asset.ID, false, rs.Subtitles, rs.CanCopy)
	vm.Subtitles = []catalogadmin.SubtitlesVM{cur}
	if playingID != "" {
		play := block(playingID, true, rs.PlayingSubtitles, rs.CanCopyPlaying)
		play.ReachesNewer = slices.ContainsFunc(cur.List, func(s catalogadmin.SubtitleVM) bool { return s.FromPlaying })
		vm.Subtitles = append(vm.Subtitles, play)
	}
	vm.WarnNoSubtitles = recordingweb.SubtitleWarning(rs)
}

// humanSize: "4,5 GB" in Polish, "4.5 GB" in English; MB below 1 GB.
func humanSize(b int64, locale string) string {
	v, unit := float64(b)/(1<<30), "GB"
	if b < 1<<30 {
		v, unit = float64(b)/(1<<20), "MB"
	}
	s := strconv.FormatFloat(v, 'f', 1, 64)
	s = strings.TrimSuffix(s, ".0")
	if locale != "en" {
		s = strings.Replace(s, ".", ",", 1)
	}
	return s + " " + unit
}

// sweep removes abandoned uploads and orphan originals, hourly, until
// ctx ends. It runs in serve, the only process that writes storage_dir.
func (m media) sweep(ctx context.Context, log *slog.Logger) {
	if m.uploads == nil {
		return
	}
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n, err := mediafiles.SweepUploads(m.dir, uploadsMaxAge, time.Now()); err != nil {
			log.Error("media sweep uploads", "error", err)
		} else if n > 0 {
			log.Info("media sweep uploads", "removed", n)
		}
		if n, err := m.svc.SweepOriginals(ctx); err != nil && ctx.Err() == nil {
			log.Error("media sweep originals", "error", err)
		} else if n > 0 {
			log.Info("media sweep originals", "removed", n)
		}
		// It goes on past errors: what it removed is logged either way.
		n, err := m.svc.SweepEncoded(ctx)
		if n > 0 {
			log.Info("media sweep encoded", "removed", n)
		}
		if err != nil && ctx.Err() == nil {
			log.Error("media sweep encoded", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
