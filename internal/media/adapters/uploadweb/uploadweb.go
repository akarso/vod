// Package uploadweb receives recordings in the admin panel over tus
// (resumable uploads), under /admin/uploads/.
package uploadweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/tus/tusd/v2/pkg/filelocker"
	"github.com/tus/tusd/v2/pkg/filestore"
	"github.com/tus/tusd/v2/pkg/handler"
	xslog "golang.org/x/exp/slog"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/admin"
)

// BasePath is where the panel's uploads live.
const BasePath = "/admin/uploads/"

// errNotSaved: every byte arrived but the recording was not stored. The
// browser retries; its HEAD finishes the save (see head).
var errNotSaved = handler.NewError("ERR_NOT_SAVED", "uploaded but not saved, try again", http.StatusInternalServerError)

type Deps struct {
	Service    *app.Service
	UploadsDir string // <storage_dir>/uploads
	MaxBytes   int64  // tusd refuses larger Upload-Length before any hook
	BaseURL    string // public origin (base_url); upload URLs are built from it, not from the request
	SameOrigin func(http.Handler) http.Handler
	Log        *slog.Logger
}

// Uploads serves the tus endpoints. Mount Routes inside /admin, behind
// RequireAdmin.
type Uploads struct {
	d   Deps
	dir string
	h   *handler.UnroutedHandler
}

// tusLog: tusd logs through x/exp/slog, not log/slog. Its warnings and
// errors (a disk filling up mid-chunk) go to stderr as JSON, like the app's
// own log; its per-request info lines are dropped.
var tusLog = xslog.New(xslog.NewJSONHandler(os.Stderr, &xslog.HandlerOptions{Level: xslog.LevelWarn})).With("component", "tusd")

func New(d Deps) (*Uploads, error) {
	dir, err := filepath.Abs(d.UploadsDir)
	if err != nil {
		return nil, fmt.Errorf("uploads: %w", err)
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	u := &Uploads{d: d, dir: dir}
	composer := handler.NewStoreComposer()
	filestore.New(dir).UseIn(composer)
	filelocker.New(dir).UseIn(composer)
	h, err := handler.NewUnroutedHandler(handler.Config{
		StoreComposer:             composer,
		BasePath:                  strings.TrimSuffix(d.BaseURL, "/") + BasePath,
		MaxSize:                   d.MaxBytes,
		DisableDownload:           true,
		DisableConcatenation:      true,
		Cors:                      &handler.CorsConfig{Disable: true},
		Logger:                    tusLog,
		PreUploadCreateCallback:   u.preCreate,
		PreFinishResponseCallback: u.preFinish,
	})
	if err != nil {
		return nil, fmt.Errorf("uploads: %w", err)
	}
	u.h = h
	return u, nil
}

// Routes registers the tus endpoints on the /admin router. Requests that
// change anything must come from the panel's own origin.
func (u *Uploads) Routes(r chi.Router) {
	tus := func(f http.HandlerFunc) http.Handler {
		return http.StripPrefix(BasePath, u.h.Middleware(f))
	}
	so := r.With(u.d.SameOrigin)
	so.Method(http.MethodPost, "/uploads/", tus(u.h.PostFile))
	r.Method(http.MethodHead, "/uploads/{id}", tus(u.head))
	so.Method(http.MethodPatch, "/uploads/{id}", tus(u.h.PatchFile))
	so.Method(http.MethodDelete, "/uploads/{id}", tus(u.h.DelFile))
}

func (u *Uploads) preCreate(ev handler.HookEvent) (handler.HTTPResponse, handler.FileInfoChanges, error) {
	none := handler.FileInfoChanges{}
	if ev.Upload.SizeIsDeferred {
		return handler.HTTPResponse{}, none, handler.NewError("ERR_LENGTH_REQUIRED", "upload length required", http.StatusBadRequest)
	}
	p, ok := admin.PrincipalFrom(ev.Context)
	if !ok {
		return handler.HTTPResponse{}, none, handler.NewError("ERR_UNAUTHORIZED", "sign in again", http.StatusUnauthorized)
	}
	meta := ev.Upload.MetaData
	err := u.d.Service.BeforeCreate(ev.Context, meta["title_id"], meta["filename"], ev.Upload.Size)
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrUploadsDisabled):
		return handler.HTTPResponse{}, none, handler.NewError("ERR_DISABLED", "uploads are not configured on this server", http.StatusServiceUnavailable)
	case errors.Is(err, domain.ErrUnknownTitle):
		return handler.HTTPResponse{}, none, handler.NewError("ERR_UNKNOWN_TITLE", "unknown title", http.StatusNotFound)
	case errors.Is(err, domain.ErrFileType):
		return handler.HTTPResponse{}, none, handler.NewError("ERR_FILE_TYPE", "file type not accepted", http.StatusUnsupportedMediaType)
	case errors.Is(err, domain.ErrTooLarge):
		return handler.HTTPResponse{}, none, handler.NewError("ERR_TOO_LARGE", "file too large", http.StatusRequestEntityTooLarge)
	case errors.Is(err, domain.ErrNoSpace):
		return handler.HTTPResponse{}, none, handler.NewError("ERR_NO_SPACE", "not enough disk space on the server", http.StatusInsufficientStorage)
	default:
		u.d.Log.ErrorContext(ev.Context, "upload.create_check_failed", "err", err)
		return handler.HTTPResponse{}, none, err
	}
	// Only these keys are kept, and the uploader always comes from the session.
	return handler.HTTPResponse{}, handler.FileInfoChanges{MetaData: handler.MetaData{
		"title_id": meta["title_id"], "filename": meta["filename"], "by": p.ID,
	}}, nil
}

func (u *Uploads) preFinish(ev handler.HookEvent) (handler.HTTPResponse, error) {
	if err := u.finish(ev.Context, ev.Upload); err != nil {
		u.d.Log.ErrorContext(ev.Context, "upload.finish_failed", "upload_id", ev.Upload.ID, "err", err)
		return handler.HTTPResponse{}, errNotSaved
	}
	return handler.HTTPResponse{}, nil
}

// finish stores the upload and drops its tus .info file. It is not
// cancelled with the request: a half-done save is worse than a late one.
func (u *Uploads) finish(ctx context.Context, info handler.FileInfo) error {
	ctx = context.WithoutCancel(ctx)
	err := u.d.Service.Finish(ctx, app.FinishInput{
		UploadID: info.ID, TitleID: info.MetaData["title_id"], Filename: info.MetaData["filename"],
		By: info.MetaData["by"], Size: info.Size, SrcPath: info.Storage["Path"],
	})
	if err != nil {
		return err
	}
	if p := info.Storage["InfoPath"]; p != "" {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			u.d.Log.WarnContext(ctx, "upload.info_remove_failed", "upload_id", info.ID, "err", err)
		}
	}
	return nil
}

// head answers tus HEAD. An upload whose bytes all arrived but whose save
// failed is finished here: the browser's retry after that failure is a
// HEAD, and on seeing the full offset it would stop without a new PATCH.
func (u *Uploads) head(w http.ResponseWriter, r *http.Request) {
	info, ok := u.complete(strings.Trim(r.URL.Path, "/"))
	if !ok {
		u.h.HeadFile(w, r)
		return
	}
	if err := u.finish(r.Context(), info); err != nil {
		u.d.Log.ErrorContext(r.Context(), "upload.finish_failed", "upload_id", info.ID, "err", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Tus-Resumable", "1.0.0")
	w.Header().Set("Upload-Offset", strconv.FormatInt(info.Size, 10))
	w.Header().Set("Upload-Length", strconv.FormatInt(info.Size, 10))
	w.WriteHeader(http.StatusOK)
}

// complete reads the .info of upload id and reports whether every byte
// arrived and the save is still pending. The data file missing next to its
// .info means a save moved it and then failed.
func (u *Uploads) complete(id string) (handler.FileInfo, bool) {
	var info handler.FileInfo
	if id == "" || strings.ContainsAny(id, `/\`) || strings.HasPrefix(id, ".") {
		return info, false
	}
	b, err := os.ReadFile(filepath.Join(u.dir, id+".info"))
	if err != nil || json.Unmarshal(b, &info) != nil || info.SizeIsDeferred || info.ID != id {
		return info, false
	}
	data := info.Storage["Path"]
	if filepath.Dir(data) != u.dir {
		return info, false
	}
	st, err := os.Stat(data)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return info, true
	case err != nil:
		return info, false
	}
	return info, st.Size() == info.Size
}
