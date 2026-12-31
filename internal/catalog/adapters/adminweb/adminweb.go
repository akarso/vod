// Package adminweb is the catalog's admin panel: title list, title form,
// publication and images. Routes mount under /admin behind identity's RequireAdmin.
package adminweb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/akarso/vod/internal/catalog/app"
	"github.com/akarso/vod/internal/catalog/domain"
	"github.com/akarso/vod/internal/platform/admin"
	"github.com/akarso/vod/internal/platform/theme"
)

// Deps are what the pages need from the composition root.
type Deps struct {
	Editor     *app.Editor
	Admin      *admin.Renderer
	SameOrigin func(http.Handler) http.Handler
	Engine     func() (*theme.Engine, error) // public links and media URLs
	SiteName   string
	Log        *slog.Logger
	// Recording describes the title's uploaded recording (media module,
	// wired in main). Nil hides the section.
	Recording func(ctx context.Context, titleID string) (RecordingVM, error)
	// ViewerAccounts is the viewer_accounts setting: off, a free title
	// cannot be watched yet, and the form says so.
	ViewerAccounts bool
}

// RecordingVM is the "Recording" section of the title form.
type RecordingVM struct {
	Enabled    bool   // uploads are configured (storage_dir)
	Has        bool   // the title has a current recording
	Name       string // its original file name
	Size       string // e.g. "4,5 GB"
	UploadedAt string
	Accept     string // the file input's accept list
	ChunkBytes int64  // tus chunk size

	// Processing of the current recording (when Has).
	Status      string // uploaded, queued, running, encoded, ready, failed, cancelled
	Pct         int
	ETA         string // "1 h 10 min"; empty when unknown
	Duration    string // "2:01:33"
	Qualities   string // "1080p, 720p"
	ErrorCode   string // translated as titles.recording_error.<code>
	ErrorDetail string
	CanCancel   bool
	CanRetry    bool
	UploadOther bool // the file was refused: another one is needed
	EncoderDown bool
	ThumbURL    string
	// PlayingSince: the upload date of the recording viewers watch, when
	// it is not the current one.
	PlayingSince string
	// RepackFailed: the ready recording's stream was not updated; viewers
	// keep the previous one (ErrorCode says why).
	RepackFailed bool

	// Subtitles: the current recording's block, then the watched one's
	// when it is another recording.
	Subtitles []SubtitlesVM
	// WarnNoSubtitles: "live" (the watched recording lost the subtitles an
	// older one had), "pending" (the newer one will lack them) or "".
	WarnNoSubtitles string
	// The languages subtitles may be in (set by the recording module; none
	// hides the upload form). SubtitleError is set by the form: the error of
	// the last upload.
	SubtitleLangs []string
	SubtitleError string
}

// SubtitlesVM is one recording's subtitles.
type SubtitlesVM struct {
	AssetID string
	Playing bool // the watched recording, while a newer one is processed
	List    []SubtitleVM
	CanCopy bool // none yet, an older recording has some
	// ReachesNewer: the watched block's changes also go to the newer
	// recording, which holds a copy of these subtitles.
	ReachesNewer bool
}

// SubtitleVM is one language's subtitles.
type SubtitleVM struct {
	Lang        string
	Cues        int
	UpdatedAt   string
	FromPlaying bool // a copy of the watched recording's; its changes come here too
	Behind      bool // a change there did not fit this recording's length
}

// uploadSlack is room for the multipart envelope and the other fields of the upload form.
const uploadSlack = 1 << 20

type handlers struct{ Deps }

// Routes registers the title pages (paths relative to /admin).
func Routes(d Deps) func(r chi.Router) {
	h := handlers{d}
	return func(r chi.Router) {
		r.Get("/titles", h.list)
		r.Get("/titles/new", h.newForm)
		r.Get("/titles/{id}", h.edit)
		r.Group(func(r chi.Router) {
			r.Use(d.SameOrigin)
			r.Post("/titles", h.create)
			r.Post("/titles/{id}", h.update)
			r.Post("/titles/{id}/publish", h.setPublished(true))
			r.Post("/titles/{id}/unpublish", h.setPublished(false))
			r.Post("/titles/{id}/free", h.setFree(true))
			r.Post("/titles/{id}/not-free", h.setFree(false))
			r.Post("/titles/{id}/images", h.addImage)
			r.Post("/titles/{id}/images/first", h.imageAction("image_first", (*app.Editor).MakeImageFirst))
			r.Post("/titles/{id}/images/delete", h.imageAction("image_deleted", (*app.Editor).DeleteImage))
		})
	}
}

// ---- view-models ---------------------------------------------------------------------

type listVM struct {
	admin.Base
	Flash  string
	Titles []listRow
}

type listRow struct {
	ID, Name, Slug, Updated string
	Year                    int
	Published               bool
}

type editVM struct {
	admin.Base
	New           bool
	ID            string
	Version       int
	Flash         string
	Conflict      bool
	Errors        []fieldError // summary, in form order
	Slug          string
	SlugLocked    bool
	Year          string
	DurationMin   string
	FieldErr      map[string]string // slug, year, duration_min → message
	Locales       []localeVM
	Published     bool
	Free          bool // free for signed-in viewers
	NoAccounts    bool // viewer accounts are off: the switch has no effect yet
	PublicURL     string
	ImagesEnabled bool
	ImageError    string
	Images        []imageVM
	Entered       map[string]string // on a conflict: typed values that differ from the current ones, by field name
	Recording     *RecordingVM      // nil: no section (new title, or no media module)
}

type fieldError struct{ ID, Message string }

type localeVM struct {
	Code, Label, Name, Synopsis, NameErr, SynopsisErr string
}

type imageVM struct {
	Path, URL string
	First     bool
}

// ---- helpers --------------------------------------------------------------------------

func (h handlers) base(r *http.Request, title string) admin.Base {
	p, _ := admin.PrincipalFrom(r.Context())
	return admin.Base{Title: title, SiteName: h.SiteName, Locale: h.Admin.Locale(), User: p.Email, Nav: h.Admin.Nav(r.URL.Path)}
}

func (h handlers) render(w http.ResponseWriter, r *http.Request, status int, page string, vm any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var buf strings.Builder
	if err := h.Admin.Render(&buf, page, vm); err != nil {
		h.fail(w, r, "render "+page, err)
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(buf.String()))
}

func (h handlers) fail(w http.ResponseWriter, r *http.Request, msg string, err error) {
	h.Log.ErrorContext(r.Context(), "catalog.admin."+msg, "err", err, "path", r.URL.Path)
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}

func (h handlers) engine() *theme.Engine {
	if h.Engine == nil {
		return nil
	}
	e, err := h.Engine()
	if err != nil {
		return nil
	}
	return e
}

func (h handlers) locales() (string, []string) { return h.Editor.Locales() }

func (h handlers) localeLabel(code string) string {
	key := "titles.lang." + code
	if l := h.Admin.T(key); l != key {
		return l
	}
	return strings.ToUpper(code)
}

func redirectOK(w http.ResponseWriter, r *http.Request, id, ok string) {
	http.Redirect(w, r, "/admin/titles/"+id+"?ok="+ok, http.StatusSeeOther)
}

var flashKeys = map[string]bool{"saved": true, "created": true, "published": true, "unpublished": true, "free": true, "not_free": true, "image_added": true, "image_first": true, "image_deleted": true,
	"subtitles_saved": true, "subtitles_deleted": true, "subtitles_copied": true,
	"subtitles_saved_live": true, "subtitles_deleted_live": true, "subtitles_copied_live": true}

func (h handlers) flash(r *http.Request) string {
	if k := r.URL.Query().Get("ok"); flashKeys[k] {
		return h.Admin.T("titles.ok." + k)
	}
	return ""
}

// subtitleError is the refused subtitle file's message ("Linia 42: …"),
// from the redirect's sub_err and sub_line; "" for an unknown code.
func (h handlers) subtitleError(r *http.Request) string {
	key := "titles.subtitles_error." + r.URL.Query().Get("sub_err")
	msg := h.Admin.T(key)
	if msg == key {
		return ""
	}
	if line, _ := strconv.Atoi(r.URL.Query().Get("sub_line")); line > 0 {
		return fmt.Sprintf(h.Admin.T("titles.subtitles_error_line"), line, msg)
	}
	return msg
}

func formVersion(r *http.Request) int {
	v, _ := strconv.Atoi(r.PostFormValue("version"))
	return v
}

// ---- list -----------------------------------------------------------------------------

func (h handlers) list(w http.ResponseWriter, r *http.Request) {
	ts, err := h.Editor.List(r.Context())
	if err != nil {
		h.fail(w, r, "list", err)
		return
	}
	def, _ := h.locales()
	vm := listVM{Base: h.base(r, h.Admin.T("titles.title")), Flash: h.flash(r)}
	for _, t := range ts {
		name := t.Texts[def].Name
		if name == "" {
			name = t.Slug
		}
		vm.Titles = append(vm.Titles, listRow{ID: t.ID, Name: name, Slug: t.Slug, Year: t.Year, Published: t.Published,
			Updated: t.UpdatedAt.Local().Format("2006-01-02 15:04")})
	}
	h.render(w, r, http.StatusOK, "titles", vm)
}

// ---- form -----------------------------------------------------------------------------

// formFrom fills the form from a stored title.
func (h handlers) formFrom(r *http.Request, t domain.AdminTitle) editVM {
	vm := h.emptyForm(r, h.Admin.T("titles.edit_title"))
	vm.ID, vm.Version, vm.Slug, vm.SlugLocked, vm.Published = t.ID, t.Version, t.Slug, t.SlugLocked(), t.Published
	vm.Free, vm.NoAccounts = t.FreeForViewers, !h.ViewerAccounts
	vm.Year, vm.DurationMin = numberField(t.Year), numberField(t.DurationMin)
	for i := range vm.Locales {
		tr := t.Texts[vm.Locales[i].Code]
		vm.Locales[i].Name, vm.Locales[i].Synopsis = tr.Name, tr.Synopsis
	}
	e := h.engine()
	if t.Published && e != nil {
		if u, err := e.Path(e.DefaultLocale(), "title", t.Slug); err == nil {
			vm.PublicURL = u
		}
	}
	for i, p := range t.Images {
		u := "/media/" + p
		if e != nil {
			u = e.Media(p)
		}
		vm.Images = append(vm.Images, imageVM{Path: p, URL: u, First: i == 0})
	}
	if h.Recording != nil {
		rec, err := h.Recording(r.Context(), t.ID)
		if err != nil {
			// The rest of the form stays usable; only the section is left out.
			h.Log.ErrorContext(r.Context(), "admin.recording_lookup_failed", "title_id", t.ID, "err", err)
		} else {
			rec.SubtitleError = h.subtitleError(r)
			vm.Recording = &rec
		}
	}
	return vm
}

func numberField(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func (h handlers) emptyForm(r *http.Request, title string) editVM {
	_, locs := h.locales()
	vm := editVM{Base: h.base(r, title), ImagesEnabled: h.Editor.ImagesEnabled(), FieldErr: map[string]string{}, Flash: h.flash(r)}
	for _, c := range locs {
		vm.Locales = append(vm.Locales, localeVM{Code: c, Label: h.localeLabel(c)})
	}
	return vm
}

// parseForm reads the submitted fields into the input and back into vm (for re-display).
func (h handlers) parseForm(r *http.Request, vm *editVM) (domain.TitleInput, domain.FieldErrors) {
	fe := domain.FieldErrors{}
	in := domain.TitleInput{Texts: map[string]domain.Translation{}}
	vm.Slug = strings.TrimSpace(r.PostFormValue("slug"))
	in.Slug = vm.Slug
	vm.Year, vm.DurationMin = strings.TrimSpace(r.PostFormValue("year")), strings.TrimSpace(r.PostFormValue("duration_min"))
	var err error
	if in.Year, err = optionalInt(vm.Year); err != nil {
		fe["year"] = "err.year_range"
	}
	if in.DurationMin, err = optionalInt(vm.DurationMin); err != nil {
		fe["duration_min"] = "err.duration_range"
	}
	def, _ := h.locales()
	for i := range vm.Locales {
		l := &vm.Locales[i]
		l.Name, l.Synopsis = r.PostFormValue("name."+l.Code), r.PostFormValue("synopsis."+l.Code)
		in.Texts[l.Code] = domain.Translation{Name: l.Name, Synopsis: l.Synopsis}
	}
	if vm.New && in.Slug == "" {
		in.Slug = domain.SuggestSlug(in.Texts[def].Name)
		vm.Slug = in.Slug // shown if it is refused, so the editor sees which address
	}
	return in, fe
}

func optionalInt(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	return strconv.Atoi(s)
}

// showErrors puts field errors next to their fields and in the summary, in form order.
func (h handlers) showErrors(vm *editVM, fe domain.FieldErrors) {
	add := func(field, id string) string {
		key, ok := fe[field]
		if !ok {
			return ""
		}
		msg := h.Admin.T(key)
		vm.Errors = append(vm.Errors, fieldError{ID: id, Message: msg})
		return msg
	}
	for _, f := range []struct{ field, id string }{{"slug", "slug"}, {"year", "year"}, {"duration_min", "duration"}} {
		if m := add(f.field, f.id); m != "" {
			vm.FieldErr[f.field] = m
		}
	}
	for i := range vm.Locales {
		l := &vm.Locales[i]
		l.NameErr = add("name."+l.Code, "name-"+l.Code)
		l.SynopsisErr = add("synopsis."+l.Code, "synopsis-"+l.Code)
	}
}

func merge(a, b domain.FieldErrors) domain.FieldErrors {
	for k, v := range b {
		if _, ok := a[k]; !ok {
			a[k] = v
		}
	}
	return a
}

func (h handlers) newForm(w http.ResponseWriter, r *http.Request) {
	vm := h.emptyForm(r, h.Admin.T("titles.new_title"))
	vm.New = true
	h.render(w, r, http.StatusOK, "title_edit", vm)
}

func (h handlers) create(w http.ResponseWriter, r *http.Request) {
	vm := h.emptyForm(r, h.Admin.T("titles.new_title"))
	vm.New, vm.Flash = true, ""
	in, fe := h.parseForm(r, &vm)
	if len(fe) > 0 {
		h.showErrors(&vm, merge(fe, h.Editor.Validate(in)))
		h.render(w, r, http.StatusUnprocessableEntity, "title_edit", vm)
		return
	}
	id, verr, err := h.Editor.Create(r.Context(), in)
	if err != nil {
		h.fail(w, r, "create", err)
		return
	}
	if verr != nil {
		h.showErrors(&vm, verr)
		h.render(w, r, http.StatusUnprocessableEntity, "title_edit", vm)
		return
	}
	redirectOK(w, r, id, "created")
}

func (h handlers) load(w http.ResponseWriter, r *http.Request) (domain.AdminTitle, bool) {
	t, err := h.Editor.Get(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, domain.ErrNotFound) {
		http.NotFound(w, r)
		return t, false
	}
	if err != nil {
		h.fail(w, r, "get", err)
		return t, false
	}
	return t, true
}

func (h handlers) edit(w http.ResponseWriter, r *http.Request) {
	t, ok := h.load(w, r)
	if !ok {
		return
	}
	h.render(w, r, http.StatusOK, "title_edit", h.formFrom(r, t))
}

func (h handlers) update(w http.ResponseWriter, r *http.Request) {
	t, ok := h.load(w, r)
	if !ok {
		return
	}
	vm := h.formFrom(r, t)
	vm.Flash = ""
	version := formVersion(r)
	vm.Version = version
	in, fe := h.parseForm(r, &vm)
	if len(fe) > 0 {
		h.showErrors(&vm, merge(fe, h.Editor.Validate(in)))
		h.render(w, r, http.StatusUnprocessableEntity, "title_edit", vm)
		return
	}
	verr, err := h.Editor.Update(r.Context(), t.ID, version, in)
	switch {
	case errors.Is(err, domain.ErrVersionConflict):
		h.conflict(w, r, t.ID, vm)
	case err != nil:
		h.fail(w, r, "update", err)
	case verr != nil:
		h.showErrors(&vm, verr)
		h.render(w, r, http.StatusUnprocessableEntity, "title_edit", vm)
	default:
		redirectOK(w, r, t.ID, "saved")
	}
}

// conflict shows the title as it is now (with the current version), and beside each
// field the value the editor typed when it differs, so nothing typed is lost.
func (h handlers) conflict(w http.ResponseWriter, r *http.Request, id string, typed editVM) {
	cur, err := h.Editor.Get(r.Context(), id)
	if err != nil {
		h.fail(w, r, "conflict reload", err)
		return
	}
	vm := h.formFrom(r, cur)
	vm.Flash, vm.Conflict, vm.Entered = "", true, map[string]string{}
	diff := func(field, typedV, curV string) {
		if strings.TrimSpace(typedV) != strings.TrimSpace(curV) {
			vm.Entered[field] = typedV
		}
	}
	diff("slug", typed.Slug, vm.Slug)
	diff("year", typed.Year, vm.Year)
	diff("duration_min", typed.DurationMin, vm.DurationMin)
	for i, l := range typed.Locales {
		diff("name."+l.Code, l.Name, vm.Locales[i].Name)
		diff("synopsis."+l.Code, l.Synopsis, vm.Locales[i].Synopsis)
	}
	h.render(w, r, http.StatusConflict, "title_edit", vm)
}

// actionResult answers a publication or image action: PRG on success, the page
// with a message on a conflict or a refused image, 404 for an unknown title or image.
func (h handlers) actionResult(w http.ResponseWriter, r *http.Request, t domain.AdminTitle, ok string, err error) {
	switch {
	case err == nil:
		redirectOK(w, r, t.ID, ok)
	case errors.Is(err, domain.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, domain.ErrVersionConflict):
		cur, gerr := h.Editor.Get(r.Context(), t.ID) // t was read before the row lock: show what won
		if gerr != nil {
			h.fail(w, r, "conflict reload", gerr)
			return
		}
		vm := h.formFrom(r, cur)
		vm.Flash, vm.Conflict = "", true
		h.render(w, r, http.StatusConflict, "title_edit", vm)
	default:
		if key := imageErrorKey(err); key != "" {
			vm := h.formFrom(r, t)
			vm.Flash, vm.ImageError = "", h.Admin.T(key)
			h.render(w, r, http.StatusUnprocessableEntity, "title_edit", vm)
			return
		}
		h.fail(w, r, ok, err)
	}
}

func imageErrorKey(err error) string {
	switch {
	case errors.Is(err, domain.ErrImageType):
		return "err.image_type"
	case errors.Is(err, app.ErrImageTooLarge):
		return "err.image_too_large"
	case errors.Is(err, app.ErrImageDimensions):
		return "err.image_dimensions"
	case errors.Is(err, app.ErrImageWebP):
		return "err.image_webp"
	case errors.Is(err, app.ErrImagesDisabled):
		return "titles.images_disabled"
	case errors.Is(err, errNoFile):
		return "err.image_missing"
	}
	return ""
}

var errNoFile = errors.New("no file in the upload")

func (h handlers) setPublished(published bool) http.HandlerFunc {
	ok := map[bool]string{true: "published", false: "unpublished"}[published]
	return func(w http.ResponseWriter, r *http.Request) {
		t, found := h.load(w, r)
		if !found {
			return
		}
		p, _ := admin.PrincipalFrom(r.Context())
		var err error
		if published {
			err = h.Editor.Publish(r.Context(), t.ID, formVersion(r), p.ID)
		} else {
			err = h.Editor.Unpublish(r.Context(), t.ID, formVersion(r), p.ID)
		}
		h.actionResult(w, r, t, ok, err)
	}
}

func (h handlers) setFree(free bool) http.HandlerFunc {
	ok := map[bool]string{true: "free", false: "not_free"}[free]
	return func(w http.ResponseWriter, r *http.Request) {
		t, found := h.load(w, r)
		if !found {
			return
		}
		h.actionResult(w, r, t, ok, h.Editor.SetFree(r.Context(), t.ID, formVersion(r), free))
	}
}

func (h handlers) addImage(w http.ResponseWriter, r *http.Request) {
	t, found := h.load(w, r)
	if !found {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, app.MaxImageBytes+uploadSlack)
	err := r.ParseMultipartForm(uploadSlack)
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		h.actionResult(w, r, t, "image_added", app.ErrImageTooLarge)
		return
	case errors.Is(err, http.ErrNotMultipart), errors.Is(err, http.ErrMissingBoundary):
		h.actionResult(w, r, t, "image_added", errNoFile)
		return
	case err != nil: // temp disk full, connection dropped…: not the editor's mistake
		h.fail(w, r, "upload", err)
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	f, _, err := r.FormFile("image")
	switch {
	case errors.Is(err, http.ErrMissingFile):
		h.actionResult(w, r, t, "image_added", errNoFile)
		return
	case err != nil:
		h.fail(w, r, "upload", err)
		return
	}
	defer f.Close()
	h.actionResult(w, r, t, "image_added", h.Editor.AddImage(r.Context(), t.ID, formVersion(r), f))
}

func (h handlers) imageAction(ok string, do func(*app.Editor, context.Context, string, int, string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t, found := h.load(w, r)
		if !found {
			return
		}
		h.actionResult(w, r, t, ok, do(h.Editor, r.Context(), t.ID, formVersion(r), r.PostFormValue("path")))
	}
}
