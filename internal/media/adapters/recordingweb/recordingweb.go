// Package recordingweb serves the panel's view of a recording's
// processing: a status the title page polls, cancel and retry, and the
// thumbnail. Routes are relative to /admin, behind the admin session.
package recordingweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/admin"
)

// Service is what the routes need from app.Service.
type Service interface {
	Status(ctx context.Context, titleID string) (app.RecordingStatus, error)
	CancelJob(ctx context.Context, titleID string) error
	RetryJob(ctx context.Context, titleID, by string) error
	// The subtitle changes report whether they reach viewers (a repack of
	// the watched recording is queued).
	UploadSubtitles(ctx context.Context, titleID, assetID, lang string, data []byte, by string) (live bool, err error)
	DeleteSubtitles(ctx context.Context, titleID, assetID, lang string) (live bool, err error)
	CopySubtitles(ctx context.Context, titleID, assetID, by string) (live bool, err error)
}

// Deps are what the routes need from the composition root.
type Deps struct {
	Service    Service
	SameOrigin func(http.Handler) http.Handler
	// Thumb is the path of an asset's thumbnail; an error refuses the id.
	Thumb func(assetID string) (string, error)
	Log   *slog.Logger
}

// Web serves the routes.
type Web struct{ d Deps }

func New(d Deps) *Web {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	return &Web{d: d}
}

// Routes registers the routes (paths relative to /admin).
func (w *Web) Routes(r chi.Router) {
	r.Get("/titles/{id}/recording/status", w.status)
	r.Get("/recordings/{asset}/thumb.jpg", w.thumb)
	so := r.With(w.d.SameOrigin)
	so.Post("/titles/{id}/recording/cancel", w.cancel)
	so.Post("/titles/{id}/recording/retry", w.retry)
	so.Post("/titles/{id}/recording/{asset}/subtitles", w.uploadSubtitles)
	so.Post("/titles/{id}/recording/{asset}/subtitles/{lang}/delete", w.deleteSubtitles)
	so.Post("/titles/{id}/recording/{asset}/subtitles/copy", w.copySubtitles)
}

// View is the recording section's state, for the page and for polling.
type View struct {
	Status      string // none, uploaded, queued, running, encoded, ready, repacking, failed, cancelled
	Pct         int
	ETA         string // "1 h 10 min", "5 min"; empty when unknown
	Final       bool   // nothing will change without an action
	CanCancel   bool
	CanRetry    bool
	UploadOther bool // the file itself was refused: retrying cannot help
	EncoderDown bool
	Duration    string // "2:01:33"
	Qualities   string // "1080p, 720p"
	ErrorCode   string
	ErrorDetail string
	ThumbURL    string
	// RepackFailed: the ready recording's stream could not be updated
	// (ErrorCode says why); viewers keep the previous one.
	RepackFailed bool
	// PlayingSince is the upload date (02.01.2006) of the recording
	// viewers watch, when that is not the current one; empty otherwise.
	PlayingSince string
}

// Describe turns a recording status into its view.
func Describe(rs app.RecordingStatus) View {
	v := describe(rs)
	if p := rs.Playing; p != nil && rs.Asset != nil && p.ID != rs.Asset.ID {
		v.PlayingSince = p.CreatedAt.Local().Format("02.01.2006")
	}
	return v
}

func describe(rs app.RecordingStatus) View {
	a, j := rs.Asset, rs.Job
	switch {
	case a == nil:
		return View{Status: "none", Final: true}
	case a.State == domain.StateReady:
		v := result("ready", rs)
		switch {
		case j != nil && j.Active(): // its stream is being updated (subtitles)
			v.Status, v.Final, v.CanCancel, v.EncoderDown = "repacking", false, !j.CancelRequested, rs.EncoderDown
		case j != nil && (j.State == domain.JobFailed || j.State == domain.JobCancelled):
			v.RepackFailed, v.ErrorCode, v.ErrorDetail = true, j.ErrorCode, j.ErrorDetail
			v.CanRetry = !domain.Permanent(j.ErrorCode)
		}
		return v
	case a.State == domain.StateEncoded && (j == nil || j.State == domain.JobSucceeded):
		v := result("encoded", rs) // encoded by an old encoder, never packaged
		v.CanRetry = true
		return v
	case j == nil:
		return View{Status: "uploaded", Final: true, CanRetry: true}
	}
	switch j.State {
	case domain.JobQueued:
		return View{Status: "queued", CanCancel: !j.CancelRequested, EncoderDown: rs.EncoderDown}
	case domain.JobRunning:
		return View{Status: "running", Pct: int(j.Progress*100 + 1e-4), ETA: eta(j.ETASeconds), CanCancel: !j.CancelRequested, EncoderDown: rs.EncoderDown}
	case domain.JobCancelled:
		return View{Status: "cancelled", Final: true, CanRetry: true}
	case domain.JobFailed:
		perm := domain.Permanent(j.ErrorCode)
		return View{Status: "failed", Final: true, CanRetry: !perm, UploadOther: perm, ErrorCode: j.ErrorCode, ErrorDetail: j.ErrorDetail}
	}
	// succeeded but the asset is not encoded: it was superseded meanwhile
	return View{Status: "uploaded", Final: true, CanRetry: true}
}

// result is the view of a processed recording: its length, qualities
// and thumbnail.
func result(status string, rs app.RecordingStatus) View {
	names := make([]string, len(rs.Renditions))
	for i, r := range rs.Renditions {
		names[i] = r.Label()
	}
	return View{Status: status, Final: true, Duration: clock(rs.Asset.DurationMS), Qualities: strings.Join(names, ", "),
		ThumbURL: "/admin/recordings/" + rs.Asset.ID + "/thumb.jpg"}
}

// eta: "1 h 10 min" or "5 min"; the same in Polish and English.
func eta(s int) string {
	if s <= 0 {
		return ""
	}
	m := (s + 59) / 60
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

func clock(ms int64) string {
	s := ms / 1000
	return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
}

func (w *Web) status(rw http.ResponseWriter, r *http.Request) {
	rs, err := w.d.Service.Status(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		w.d.Log.ErrorContext(r.Context(), "recording.status_failed", "err", err)
		http.Error(rw, "status unavailable", http.StatusInternalServerError)
		return
	}
	v := Describe(rs)
	rw.Header().Set("Content-Type", "application/json")
	rw.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(rw).Encode(map[string]any{"status": v.Status, "pct": v.Pct, "eta": v.ETA, "final": v.Final, "encoderDown": v.EncoderDown})
}

// act runs a button's action and goes back to the title page. A state
// that no longer allows the action also goes back: the page shows why.
func (w *Web) act(rw http.ResponseWriter, r *http.Request, name string, do func(ctx context.Context, titleID string) error) {
	id := chi.URLParam(r, "id")
	if err := do(r.Context(), id); err != nil && !errors.Is(err, domain.ErrJobState) {
		w.d.Log.ErrorContext(r.Context(), "recording."+name+"_failed", "title_id", id, "err", err)
		http.Error(rw, "action failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(rw, r, "/admin/titles/"+id, http.StatusSeeOther)
}

func (w *Web) cancel(rw http.ResponseWriter, r *http.Request) {
	w.act(rw, r, "cancel", w.d.Service.CancelJob)
}

func (w *Web) retry(rw http.ResponseWriter, r *http.Request) {
	p, _ := admin.PrincipalFrom(r.Context())
	w.act(rw, r, "retry", func(ctx context.Context, id string) error { return w.d.Service.RetryJob(ctx, id, p.ID) })
}

func (w *Web) thumb(rw http.ResponseWriter, r *http.Request) {
	p, err := w.d.Thumb(chi.URLParam(r, "asset"))
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(rw, r)
		return
	}
	rw.Header().Set("Content-Type", "image/jpeg")
	rw.Header().Set("Cache-Control", "private, max-age=300")
	http.ServeContent(rw, r, "thumb.jpg", st.ModTime(), f)
}

// subtitleForm is the most a subtitle upload's request may carry.
const subtitleForm = domain.MaxSubtitleBytes + 64<<10

// subtitlesDone goes back to the title page's subtitles: with ok on
// success, with the file's error and line when it was refused.
// subtitlesDone redirects to the title page; ok is the flash of a change,
// with "_live" when it reaches viewers.
func (w *Web) subtitlesDone(rw http.ResponseWriter, r *http.Request, ok string, live bool, err error) {
	id := chi.URLParam(r, "id")
	to := "/admin/titles/" + id
	var se *domain.SubtitleError
	switch {
	case err == nil && live:
		to += "?ok=" + ok + "_live"
	case err == nil:
		to += "?ok=" + ok
	case errors.As(err, &se):
		to += fmt.Sprintf("?sub_err=%s&sub_line=%d", se.Code, se.Line)
	case errors.Is(err, domain.ErrJobState), errors.Is(err, app.ErrSubtitleLang):
		// the page shows the state as it is now
	default:
		w.d.Log.ErrorContext(r.Context(), "recording.subtitles_failed", "title_id", id, "err", err)
		http.Error(rw, "action failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(rw, r, to+"#subtitles", http.StatusSeeOther)
}

func (w *Web) uploadSubtitles(rw http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(rw, r.Body, subtitleForm)
	if err := r.ParseMultipartForm(subtitleForm); err != nil {
		var mbe *http.MaxBytesError
		code := "no_file"
		if errors.As(err, &mbe) {
			code = domain.SubTooLarge
		}
		w.subtitlesDone(rw, r, "", false, &domain.SubtitleError{Code: code})
		return
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		w.subtitlesDone(rw, r, "", false, &domain.SubtitleError{Code: "no_file"})
		return
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, domain.MaxSubtitleBytes+1))
	if err != nil {
		w.subtitlesDone(rw, r, "", false, err)
		return
	}
	p, _ := admin.PrincipalFrom(r.Context())
	live, err := w.d.Service.UploadSubtitles(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "asset"), r.FormValue("lang"), data, p.ID)
	w.subtitlesDone(rw, r, "subtitles_saved", live, err)
}

func (w *Web) deleteSubtitles(rw http.ResponseWriter, r *http.Request) {
	live, err := w.d.Service.DeleteSubtitles(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "asset"), chi.URLParam(r, "lang"))
	w.subtitlesDone(rw, r, "subtitles_deleted", live, err)
}

func (w *Web) copySubtitles(rw http.ResponseWriter, r *http.Request) {
	p, _ := admin.PrincipalFrom(r.Context())
	live, err := w.d.Service.CopySubtitles(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "asset"), p.ID)
	w.subtitlesDone(rw, r, "subtitles_copied", live, err)
}

// SubtitleWarning: "live" when the recording viewers watch has no
// subtitles and an older one had; "pending" when the newer recording
// being processed lacks a language the watched one has; else "".
func SubtitleWarning(rs app.RecordingStatus) string {
	p := rs.Playing
	switch {
	case p == nil || rs.Asset == nil:
		return ""
	case p.ID == rs.Asset.ID:
		if len(rs.Subtitles) == 0 && rs.CanCopy {
			return "live"
		}
	case len(rs.PlayingSubtitles) == 0 && rs.CanCopyPlaying:
		return "live"
	case lacksAny(rs.Subtitles, rs.PlayingSubtitles):
		return "pending"
	}
	return ""
}

// lacksAny reports whether have lacks a language of want.
func lacksAny(have, want []domain.SubtitleInfo) bool {
	for _, w := range want {
		if !slices.ContainsFunc(have, func(h domain.SubtitleInfo) bool { return h.Lang == w.Lang }) {
			return true
		}
	}
	return false
}
