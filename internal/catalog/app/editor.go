package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/akarso/vod/internal/catalog/domain"
)

// MaxImageBytes is the largest image an editor may upload.
const MaxImageBytes = 10 << 20

// MaxImageSide is the largest width or height, in pixels, of an uploaded image.
const MaxImageSide = 8000

// panelImagePrefix is where panel uploads live under the media dir; only files
// there are ever deleted from disk (imported images belong to the operator).
const panelImagePrefix = "titles/"

var (
	ErrImageTooLarge  = errors.New("catalog: image larger than 10 MB")
	ErrImagesDisabled = errors.New("catalog: images need a media dir")
	// ErrImageDimensions: wider or taller than MaxImageSide.
	ErrImageDimensions = errors.New("catalog: image wider or taller than 8000 px")
	// ErrImageWebP: WebP cannot be cleaned of metadata here (no encoder in the stdlib).
	ErrImageWebP = errors.New("catalog: WebP images are not accepted")
)

// AdminRepository is the write side of the catalog for the admin panel.
// Get of an unknown id is domain.ErrNotFound; a stale version is
// domain.ErrVersionConflict; a duplicate slug is domain.ErrSlugTaken. Every
// change bumps the title's version.
type AdminRepository interface {
	ListAll(ctx context.Context) ([]domain.AdminTitle, error)
	Get(ctx context.Context, id string) (domain.AdminTitle, error)
	Create(ctx context.Context, in domain.TitleInput) (id string, err error)
	Update(ctx context.Context, id string, version int, in domain.TitleInput) error
	SetPublished(ctx context.Context, id string, version int, published bool, byUserID string) error
	SetFree(ctx context.Context, id string, version int, free bool) error
	AddImage(ctx context.Context, id string, version int, path string) error
	MoveImageFirst(ctx context.Context, id string, version int, path string) error
	RemoveImage(ctx context.Context, id string, version int, path string) error
}

// ImageStore keeps image files under the media dir. Delete of a missing file is nil.
type ImageStore interface {
	Put(ctx context.Context, name string, r io.Reader) error
	Delete(ctx context.Context, name string) error
}

// Editor holds the admin panel's title use cases.
type Editor struct {
	repo          AdminRepository
	images        ImageStore // nil = no media dir
	defaultLocale string
	locales       []string
	now           func() time.Time
}

// NewEditor builds the editor; images may be nil when no media dir is configured.
func NewEditor(repo AdminRepository, images ImageStore, defaultLocale string, locales []string, now func() time.Time) *Editor {
	return &Editor{repo: repo, images: images, defaultLocale: defaultLocale, locales: locales, now: now}
}

func (e *Editor) ImagesEnabled() bool { return e.images != nil }

// Locales are the default locale and the locales the form offers (the theme's).
func (e *Editor) Locales() (string, []string) { return e.defaultLocale, slices.Clone(e.locales) }

// Validate checks input with the editor's clock and locales (the same rule Create and Update apply).
func (e *Editor) Validate(in domain.TitleInput) domain.FieldErrors {
	return normalize(in).Validate(e.defaultLocale, e.locales, e.now().Year())
}

func (e *Editor) List(ctx context.Context) ([]domain.AdminTitle, error) { return e.repo.ListAll(ctx) }

func (e *Editor) Get(ctx context.Context, id string) (domain.AdminTitle, error) {
	return e.repo.Get(ctx, id)
}

// normalize trims texts and drops locales left with neither name nor synopsis.
func normalize(in domain.TitleInput) domain.TitleInput {
	in.Slug = strings.TrimSpace(in.Slug)
	texts := make(map[string]domain.Translation, len(in.Texts))
	for loc, tr := range in.Texts {
		tr = domain.Translation{Name: strings.TrimSpace(tr.Name), Synopsis: strings.TrimSpace(tr.Synopsis)}
		if tr.Name != "" || tr.Synopsis != "" {
			texts[loc] = tr
		}
	}
	in.Texts = texts
	return in
}

// Create adds a draft title. Invalid input is returned as field errors, not err.
func (e *Editor) Create(ctx context.Context, in domain.TitleInput) (string, domain.FieldErrors, error) {
	in = normalize(in)
	if fe := in.Validate(e.defaultLocale, e.locales, e.now().Year()); fe != nil {
		return "", fe, nil
	}
	id, err := e.repo.Create(ctx, in)
	if errors.Is(err, domain.ErrSlugTaken) {
		return "", domain.FieldErrors{"slug": "err.slug_taken"}, nil
	}
	return id, nil, err
}

// Update saves the title's content at version. Once published, the slug is fixed.
func (e *Editor) Update(ctx context.Context, id string, version int, in domain.TitleInput) (domain.FieldErrors, error) {
	in = normalize(in)
	cur, err := e.repo.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	fe := in.Validate(e.defaultLocale, e.locales, e.now().Year())
	if cur.SlugLocked() && in.Slug != cur.Slug {
		if fe == nil {
			fe = domain.FieldErrors{}
		}
		fe["slug"] = "err.slug_locked"
	}
	if fe != nil {
		return fe, nil
	}
	for loc, tr := range cur.Texts { // languages the form does not offer (e.g. after a theme change) are kept
		if !slices.Contains(e.locales, loc) {
			in.Texts[loc] = tr
		}
	}
	err = e.repo.Update(ctx, id, version, in)
	switch {
	case errors.Is(err, domain.ErrSlugTaken):
		return domain.FieldErrors{"slug": "err.slug_taken"}, nil
	case errors.Is(err, domain.ErrSlugLocked): // published between our read and the write
		return domain.FieldErrors{"slug": "err.slug_locked"}, nil
	}
	return nil, err
}

func (e *Editor) Publish(ctx context.Context, id string, version int, byUserID string) error {
	return e.repo.SetPublished(ctx, id, version, true, byUserID)
}

func (e *Editor) Unpublish(ctx context.Context, id string, version int, byUserID string) error {
	return e.repo.SetPublished(ctx, id, version, false, byUserID)
}

// SetFree marks a title free (or not) for signed-in viewers.
func (e *Editor) SetFree(ctx context.Context, id string, version int, free bool) error {
	return e.repo.SetFree(ctx, id, version, free)
}

// AddImage stores an uploaded JPEG or PNG (≤ 10 MB, ≤ MaxImageSide px a side)
// as titles/<slug>/<uuid>.<ext> and appends it to the title's images. The file is
// re-encoded first, so it is published without metadata (see cleanImage).
// WebP is refused: it cannot be re-encoded with the standard library.
func (e *Editor) AddImage(ctx context.Context, id string, version int, r io.Reader) error {
	if e.images == nil {
		return ErrImagesDisabled
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxImageBytes+1))
	if err != nil {
		return err
	}
	if len(data) > MaxImageBytes {
		return ErrImageTooLarge
	}
	ext, err := domain.ImageExtFor(data[:min(len(data), 512)])
	if err != nil {
		return err
	}
	if data, err = cleanImage(ext, data); err != nil {
		return err
	}
	t, err := e.repo.Get(ctx, id)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%s%s/%s.%s", panelImagePrefix, t.Slug, uuid.NewString(), ext)
	if err := e.images.Put(ctx, name, bytes.NewReader(data)); err != nil {
		return err
	}
	if err := e.repo.AddImage(ctx, id, version, name); err != nil {
		e.deleteFile(ctx, name)
		return err
	}
	return nil
}

func (e *Editor) MakeImageFirst(ctx context.Context, id string, version int, path string) error {
	return e.repo.MoveImageFirst(ctx, id, version, path)
}

// DeleteImage unlinks the image, then removes its file when the panel made it.
// A file that cannot be removed is only logged: the title is already correct.
func (e *Editor) DeleteImage(ctx context.Context, id string, version int, path string) error {
	if err := e.repo.RemoveImage(ctx, id, version, path); err != nil {
		return err
	}
	if e.images != nil && strings.HasPrefix(path, panelImagePrefix) {
		e.deleteFile(ctx, path)
	}
	return nil
}

func (e *Editor) deleteFile(ctx context.Context, name string) {
	if err := e.images.Delete(ctx, name); err != nil {
		slog.WarnContext(ctx, "catalog.image.delete_failed", "path", name, "err", err)
	}
}
