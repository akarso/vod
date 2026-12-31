package app_test

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"io"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/akarso/vod/internal/catalog/app"
	"github.com/akarso/vod/internal/catalog/domain"
)

// fakeAdmin is an in-memory AdminRepository with versions.
type fakeAdmin struct {
	titles    map[string]*domain.AdminTitle
	nextID    int
	createErr error
	addErr    error
	updateErr error
	calls     []string
	published []string // "id:true:user"
}

func newFakeAdmin() *fakeAdmin { return &fakeAdmin{titles: map[string]*domain.AdminTitle{}} }

func (f *fakeAdmin) put(t domain.AdminTitle) { f.titles[t.ID] = &t }

func (f *fakeAdmin) ListAll(context.Context) ([]domain.AdminTitle, error) {
	var out []domain.AdminTitle
	for _, t := range f.titles {
		out = append(out, *t)
	}
	return out, nil
}

func (f *fakeAdmin) Get(_ context.Context, id string) (domain.AdminTitle, error) {
	t, ok := f.titles[id]
	if !ok {
		return domain.AdminTitle{}, domain.ErrNotFound
	}
	return *t, nil
}

func (f *fakeAdmin) Create(_ context.Context, in domain.TitleInput) (string, error) {
	f.calls = append(f.calls, "create")
	if f.createErr != nil {
		return "", f.createErr
	}
	f.nextID++
	id := "t" + string(rune('0'+f.nextID))
	f.put(domain.AdminTitle{ID: id, Slug: in.Slug, Version: 1, Texts: in.Texts})
	return id, nil
}

func (f *fakeAdmin) bump(id string, version int) (*domain.AdminTitle, error) {
	t, ok := f.titles[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	if t.Version != version {
		return nil, domain.ErrVersionConflict
	}
	t.Version++
	return t, nil
}

func (f *fakeAdmin) Update(_ context.Context, id string, version int, in domain.TitleInput) error {
	f.calls = append(f.calls, "update")
	if f.updateErr != nil {
		return f.updateErr
	}
	t, err := f.bump(id, version)
	if err != nil {
		return err
	}
	t.Slug, t.Year, t.DurationMin, t.Texts = in.Slug, in.Year, in.DurationMin, in.Texts
	return nil
}

func (f *fakeAdmin) SetPublished(_ context.Context, id string, version int, published bool, by string) error {
	t, err := f.bump(id, version)
	if err != nil {
		return err
	}
	t.Published = published
	f.published = append(f.published, id+":"+map[bool]string{true: "true", false: "false"}[published]+":"+by)
	return nil
}

func (f *fakeAdmin) SetFree(_ context.Context, id string, version int, free bool) error {
	t, err := f.bump(id, version)
	if err != nil {
		return err
	}
	t.FreeForViewers = free
	return nil
}

func (f *fakeAdmin) AddImage(_ context.Context, id string, version int, path string) error {
	f.calls = append(f.calls, "add:"+path)
	if f.addErr != nil {
		return f.addErr
	}
	t, err := f.bump(id, version)
	if err != nil {
		return err
	}
	t.Images = append(t.Images, path)
	return nil
}

func (f *fakeAdmin) MoveImageFirst(_ context.Context, id string, version int, path string) error {
	f.calls = append(f.calls, "first:"+path)
	_, err := f.bump(id, version)
	return err
}

func (f *fakeAdmin) RemoveImage(_ context.Context, id string, version int, path string) error {
	f.calls = append(f.calls, "remove:"+path)
	_, err := f.bump(id, version)
	return err
}

// fakeStore records Put/Delete and shares the call log with the repo.
type fakeStore struct {
	repo      *fakeAdmin
	files     map[string][]byte
	deleteErr error
}

func (s *fakeStore) Put(_ context.Context, name string, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.files[name] = b
	s.repo.calls = append(s.repo.calls, "put:"+name)
	return nil
}

func (s *fakeStore) Delete(_ context.Context, name string) error {
	s.repo.calls = append(s.repo.calls, "delete:"+name)
	delete(s.files, name)
	return s.deleteErr
}

var fixedNow = func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }

func newEditor(t *testing.T) (*app.Editor, *fakeAdmin, *fakeStore) {
	t.Helper()
	repo := newFakeAdmin()
	store := &fakeStore{repo: repo, files: map[string][]byte{}}
	return app.NewEditor(repo, store, "pl", []string{"pl", "en"}, fixedNow), repo, store
}

func input(slug string) domain.TitleInput {
	return domain.TitleInput{Slug: slug, Texts: map[string]domain.Translation{"pl": {Name: "Wesele"}}}
}

func TestEditor_CreateValidates(t *testing.T) {
	ed, repo, _ := newEditor(t)
	in := input("wesele")
	in.Texts = map[string]domain.Translation{}
	_, fe, err := ed.Create(context.Background(), in)
	if err != nil || fe["name.pl"] != "err.required" {
		t.Fatalf("Create = %v, %v", fe, err)
	}
	if len(repo.calls) != 0 {
		t.Fatalf("repo called: %v", repo.calls)
	}
}

func TestEditor_CreateTrimsAndDropsEmptyLocales(t *testing.T) {
	ed, repo, _ := newEditor(t)
	in := input("wesele")
	in.Texts["pl"] = domain.Translation{Name: "  Wesele  ", Synopsis: " Dramat. "}
	in.Texts["en"] = domain.Translation{}
	id, fe, err := ed.Create(context.Background(), in)
	if err != nil || fe != nil {
		t.Fatalf("Create = %v, %v", fe, err)
	}
	got := repo.titles[id].Texts
	if len(got) != 1 || got["pl"] != (domain.Translation{Name: "Wesele", Synopsis: "Dramat."}) {
		t.Fatalf("texts = %#v", got)
	}
}

func TestEditor_CreateSlugTakenIsFieldError(t *testing.T) {
	ed, repo, _ := newEditor(t)
	repo.createErr = domain.ErrSlugTaken
	_, fe, err := ed.Create(context.Background(), input("wesele"))
	if err != nil || fe["slug"] != "err.slug_taken" {
		t.Fatalf("Create = %v, %v", fe, err)
	}
}

func TestEditor_UpdateVersionConflict(t *testing.T) {
	ed, repo, _ := newEditor(t)
	repo.put(domain.AdminTitle{ID: "a", Slug: "wesele", Version: 3})
	_, err := ed.Update(context.Background(), "a", 2, input("wesele"))
	if !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("Update err = %v", err)
	}
}

func TestEditor_SlugLockedAfterUnpublish(t *testing.T) {
	ed, repo, _ := newEditor(t)
	first := fixedNow()
	repo.put(domain.AdminTitle{ID: "a", Slug: "wesele", Version: 1, FirstPublishedAt: &first})
	fe, err := ed.Update(context.Background(), "a", 1, input("wesele-2"))
	if err != nil || fe["slug"] != "err.slug_locked" {
		t.Fatalf("Update new slug = %v, %v", fe, err)
	}
	fe, err = ed.Update(context.Background(), "a", 1, input("wesele"))
	if err != nil || fe != nil {
		t.Fatalf("Update same slug = %v, %v", fe, err)
	}
}

func TestEditor_SlugLockedByRepoIsFieldError(t *testing.T) {
	ed, repo, _ := newEditor(t)
	repo.put(domain.AdminTitle{ID: "a", Slug: "wesele", Version: 1})
	repo.updateErr = domain.ErrSlugLocked
	fe, err := ed.Update(context.Background(), "a", 1, input("inny"))
	if err != nil || fe["slug"] != "err.slug_locked" {
		t.Fatalf("Update = %v, %v", fe, err)
	}
}

func TestEditor_UpdateUnknownID(t *testing.T) {
	ed, _, _ := newEditor(t)
	if _, err := ed.Update(context.Background(), "nope", 1, input("x")); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestEditor_SetFree(t *testing.T) {
	ed, repo, _ := newEditor(t)
	repo.put(domain.AdminTitle{ID: "a", Slug: "wesele", Version: 1})
	if err := ed.SetFree(context.Background(), "a", 1, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.Get(context.Background(), "a"); !got.FreeForViewers || got.Version != 2 {
		t.Fatalf("after SetFree %+v", got)
	}
	if err := ed.SetFree(context.Background(), "a", 1, false); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("stale: %v", err)
	}
}

func TestEditor_PublishPassesUser(t *testing.T) {
	ed, repo, _ := newEditor(t)
	repo.put(domain.AdminTitle{ID: "a", Slug: "wesele", Version: 1})
	if err := ed.Publish(context.Background(), "a", 1, "u1"); err != nil {
		t.Fatal(err)
	}
	if err := ed.Unpublish(context.Background(), "a", 2, "u2"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"a:true:u1", "a:false:u2"}; !slices.Equal(repo.published, want) {
		t.Fatalf("published = %v", repo.published)
	}
}

// jpegFile is a small valid JPEG.
var jpegFile = func() []byte {
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, halves(32, 16), nil)
	return buf.Bytes()
}()

func TestEditor_AddImageNamesAndChecksType(t *testing.T) {
	ed, repo, store := newEditor(t)
	repo.put(domain.AdminTitle{ID: "a", Slug: "wesele", Version: 1})
	if err := ed.AddImage(context.Background(), "a", 1, bytes.NewReader(jpegFile)); err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^titles/wesele/[0-9a-f-]{36}\.jpg$`)
	imgs := repo.titles["a"].Images
	if len(imgs) != 1 || !re.MatchString(imgs[0]) || len(store.files[imgs[0]]) == 0 {
		t.Fatalf("images = %v, files = %d", imgs, len(store.files))
	}

	repo.calls = nil
	if err := ed.AddImage(context.Background(), "a", 2, bytes.NewReader([]byte("<html><body>hi</body></html>"))); !errors.Is(err, domain.ErrImageType) {
		t.Fatalf("html err = %v", err)
	}
	big := append(slices.Clone(jpegFile), make([]byte, app.MaxImageBytes-len(jpegFile)+1)...)
	if err := ed.AddImage(context.Background(), "a", 2, bytes.NewReader(big)); !errors.Is(err, app.ErrImageTooLarge) {
		t.Fatalf("big err = %v", err)
	}
	if len(repo.calls) != 0 {
		t.Fatalf("calls after rejects = %v", repo.calls)
	}
	exact := append(slices.Clone(jpegFile), make([]byte, app.MaxImageBytes-len(jpegFile))...) // padding after EOI
	if err := ed.AddImage(context.Background(), "a", 2, bytes.NewReader(exact)); err != nil {
		t.Fatalf("exactly 10 MB err = %v", err)
	}
}

func TestEditor_AddImageRepoFailRemovesFile(t *testing.T) {
	ed, repo, store := newEditor(t)
	repo.put(domain.AdminTitle{ID: "a", Slug: "wesele", Version: 1})
	repo.addErr = domain.ErrVersionConflict
	if err := ed.AddImage(context.Background(), "a", 1, bytes.NewReader(jpegFile)); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("err = %v", err)
	}
	if len(store.files) != 0 {
		t.Fatalf("file left behind: %v (calls %v)", store.files, repo.calls)
	}
}

func TestEditor_DeleteImageOnlyRemovesPanelFiles(t *testing.T) {
	ed, repo, _ := newEditor(t)
	repo.put(domain.AdminTitle{ID: "a", Slug: "x", Version: 1})
	if err := ed.DeleteImage(context.Background(), "a", 1, "titles/x/a.jpg"); err != nil {
		t.Fatal(err)
	}
	if err := ed.DeleteImage(context.Background(), "a", 2, "wesele.jpg"); err != nil {
		t.Fatal(err)
	}
	want := []string{"remove:titles/x/a.jpg", "delete:titles/x/a.jpg", "remove:wesele.jpg"}
	if !slices.Equal(repo.calls, want) {
		t.Fatalf("calls = %v", repo.calls)
	}
}

func TestEditor_DeleteImageMissingFileStillUnlinks(t *testing.T) {
	ed, repo, store := newEditor(t)
	repo.put(domain.AdminTitle{ID: "a", Slug: "x", Version: 1})
	store.deleteErr = errors.New("gone")
	if err := ed.DeleteImage(context.Background(), "a", 1, "titles/x/a.jpg"); err != nil {
		t.Fatalf("err = %v", err)
	}
	if want := []string{"remove:titles/x/a.jpg", "delete:titles/x/a.jpg"}; !slices.Equal(repo.calls, want) {
		t.Fatalf("calls = %v", repo.calls)
	}
}

func TestEditor_DeleteImageConflictKeepsFile(t *testing.T) {
	ed, repo, _ := newEditor(t)
	repo.put(domain.AdminTitle{ID: "a", Slug: "x", Version: 2})
	if err := ed.DeleteImage(context.Background(), "a", 1, "titles/x/a.jpg"); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("err = %v", err)
	}
	if want := []string{"remove:titles/x/a.jpg"}; !slices.Equal(repo.calls, want) {
		t.Fatalf("calls = %v", repo.calls)
	}
}

func TestEditor_ImagesDisabled(t *testing.T) {
	repo := newFakeAdmin()
	repo.put(domain.AdminTitle{ID: "a", Slug: "x", Version: 1})
	ed := app.NewEditor(repo, nil, "pl", []string{"pl"}, fixedNow)
	if ed.ImagesEnabled() {
		t.Fatal("ImagesEnabled with nil store")
	}
	if err := ed.AddImage(context.Background(), "a", 1, bytes.NewReader(jpegFile)); !errors.Is(err, app.ErrImagesDisabled) {
		t.Fatalf("err = %v", err)
	}
	if err := ed.DeleteImage(context.Background(), "a", 1, "titles/x/a.jpg"); err != nil {
		t.Fatalf("delete without store err = %v", err)
	}
}

// A translation in a language the theme no longer lists is kept on save, not wiped.
func TestEditor_UpdateKeepsTranslationsOutsideThemeLocales(t *testing.T) {
	ed, repo, _ := newEditor(t) // theme locales: pl, en
	repo.put(domain.AdminTitle{ID: "a", Slug: "wesele", Version: 1, Texts: map[string]domain.Translation{
		"pl": {Name: "Wesele"}, "de": {Name: "Die Hochzeit", Synopsis: "Drama."},
	}})
	if fe, err := ed.Update(context.Background(), "a", 1, input("wesele")); err != nil || fe != nil {
		t.Fatalf("Update = %v, %v", fe, err)
	}
	if got := repo.titles["a"].Texts["de"]; got.Name != "Die Hochzeit" {
		t.Fatalf("de translation lost: %+v", repo.titles["a"].Texts)
	}
}

func TestEditor_ValidateUsesEditorClockAndLocales(t *testing.T) {
	ed, _, _ := newEditor(t) // clock: 2026
	in := input("wesele")
	in.Year = 2029
	if fe := ed.Validate(in); fe["year"] != "err.year_range" {
		t.Fatalf("Validate = %v", fe)
	}
	if def, locs := ed.Locales(); def != "pl" || len(locs) != 2 {
		t.Fatalf("Locales = %q %v", def, locs)
	}
}
