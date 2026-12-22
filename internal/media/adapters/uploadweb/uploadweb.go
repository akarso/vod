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
	"sync"
	"time"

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
	d      Deps
	dir    string
	h      *handler.UnroutedHandler
	locker filelocker.FileLocker
	// createMu makes the space check and the creation of the upload's .info
	// one step, so two uploads created together cannot both count the same
	// free space (the check subtracts what uploads already announced).
	createMu sync.Mutex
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
	u.locker = filelocker.New(dir)
	u.locker.UseIn(composer)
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
	so.Method(http.MethodPost, "/uploads/", tus(u.create))
	r.Method(http.MethodHead, "/uploads/{id}", tus(u.head))
	so.Method(http.MethodPatch, "/uploads/{id}", tus(u.h.PatchFile))
	so.Method(http.MethodDelete, "/uploads/{id}", tus(u.h.DelFile))
}

// create serialises upload creation (see createMu). Creation with an upload
// body is refused, so no stream of bytes can hold the lock; the panel sends
// data only in PATCH.
func (u *Uploads) create(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > 0 || r.Header.Get("Content-Type") == "application/offset+octet-stream" {
		w.Header().Set("Tus-Resumable", "1.0.0")
		http.Error(w, "send the data with PATCH", http.StatusBadRequest)
		return
	}
	u.createMu.Lock()
	defer u.createMu.Unlock()
	u.h.PostFile(w, r)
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

// head answers tus HEAD, with two cases tusd alone gets wrong for the panel:
//
//   - Every byte arrived but the save failed. The browser's retry after that
//     failure is a HEAD, and on seeing the full offset it would stop without a
//     new PATCH, so the save is finished here. If it fails again the answer is
//     423: tus-js-client 4 retries a HEAD only on 423 and starts a brand-new
//     upload, from byte 0, on any other non-2xx answer.
//   - The upload was saved (its .info is gone) and the reply to the last PATCH
//     was lost. It reads as complete, so the browser does not send it again.
func (u *Uploads) head(w http.ResponseWriter, r *http.Request) {
	id := strings.Trim(r.URL.Path, "/")
	info, ok := u.complete(id)
	if ok {
		u.finishOnHead(w, r, info)
		return
	}
	if !validID(id) {
		u.h.HeadFile(w, r)
		return
	}
	if _, err := os.Stat(filepath.Join(u.dir, id+".info")); errors.Is(err, fs.ErrNotExist) {
		size, saved, err := u.d.Service.SavedSize(r.Context(), id)
		if err != nil {
			u.d.Log.ErrorContext(r.Context(), "upload.saved_lookup_failed", "upload_id", id, "err", err)
			tusStatus(w, http.StatusLocked) // retried by the client, not restarted
			return
		}
		if saved {
			tusDone(w, size)
			return
		}
	}
	u.h.HeadFile(w, r)
}

// finishOnHead runs the save under the upload's tus lock, so it never
// overlaps a PATCH of the same upload. (The save can run twice safely anyway:
// Adopt and the insert are repeatable. Keep it so.)
func (u *Uploads) finishOnHead(w http.ResponseWriter, r *http.Request, info handler.FileInfo) {
	lock, err := u.locker.NewLock(info.ID)
	if err != nil {
		tusStatus(w, http.StatusLocked)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := lock.Lock(ctx, func() {}); err != nil {
		tusStatus(w, http.StatusLocked)
		return
	}
	defer func() { _ = lock.Unlock() }()
	if err := u.finish(r.Context(), info); err != nil {
		u.d.Log.ErrorContext(r.Context(), "upload.finish_failed", "upload_id", info.ID, "err", err)
		tusStatus(w, http.StatusLocked)
		return
	}
	tusDone(w, info.Size)
}

func tusStatus(w http.ResponseWriter, status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Tus-Resumable", "1.0.0")
	w.WriteHeader(status)
}

func tusDone(w http.ResponseWriter, size int64) {
	w.Header().Set("Upload-Offset", strconv.FormatInt(size, 10))
	w.Header().Set("Upload-Length", strconv.FormatInt(size, 10))
	tusStatus(w, http.StatusOK)
}

func validID(id string) bool {
	return id != "" && !strings.ContainsAny(id, `/\`) && !strings.HasPrefix(id, ".")
}

// complete reads the .info of upload id and reports whether every byte
// arrived and the save is still pending. The data file missing next to its
// .info means a save moved it and then failed.
func (u *Uploads) complete(id string) (handler.FileInfo, bool) {
	var info handler.FileInfo
	if !validID(id) {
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
