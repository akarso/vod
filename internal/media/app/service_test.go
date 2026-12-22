package app_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

const gb = int64(1) << 30

var (
	limits = domain.Limits{MaxBytes: 200 * gb, ReserveBytes: 20 * gb}
	t0     = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
)

type fakeRepo struct {
	assets     []domain.Asset
	insertErr  error
	superseded []domain.Asset
	known      map[string]bool

	states     map[string]domain.AssetState
	jobs       map[string]*domain.Job // latest job per asset
	seen       time.Time
	renditions []domain.Rendition
	cancelled  []string
	retried    []string
}

func (r *fakeRepo) LatestJob(_ context.Context, assetID string) (*domain.Job, error) {
	return r.jobs[assetID], nil
}

func (r *fakeRepo) RequestCancel(_ context.Context, assetID string) error {
	r.cancelled = append(r.cancelled, assetID)
	return nil
}

func (r *fakeRepo) Retry(_ context.Context, assetID, _ string) error {
	r.retried = append(r.retried, assetID)
	return nil
}

func (r *fakeRepo) AssetStates(_ context.Context, ids []string) (map[string]domain.AssetState, error) {
	out := map[string]domain.AssetState{}
	for _, id := range ids {
		if st, ok := r.states[id]; ok {
			out[id] = st
		}
	}
	return out, nil
}

func (r *fakeRepo) EncoderSeen(context.Context) (time.Time, error) { return r.seen, nil }

func (r *fakeRepo) Renditions(context.Context, string) ([]domain.Rendition, error) {
	return r.renditions, nil
}

func (r *fakeRepo) Insert(_ context.Context, a domain.Asset) (bool, []domain.Asset, error) {
	if r.insertErr != nil {
		return false, nil, r.insertErr
	}
	for _, x := range r.assets {
		if x.UploadID == a.UploadID {
			return false, nil, nil
		}
	}
	r.assets = append(r.assets, a)
	return true, r.superseded, nil
}

func (r *fakeRepo) Current(_ context.Context, titleID string) (*domain.Asset, error) {
	for i := len(r.assets) - 1; i >= 0; i-- {
		if r.assets[i].TitleID == titleID {
			return &r.assets[i], nil
		}
	}
	return nil, nil
}

func (r *fakeRepo) KnownKeys(_ context.Context, keys []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, k := range keys {
		if r.known[k] {
			out[k] = true
		}
	}
	return out, nil
}

func (r *fakeRepo) SavedSize(_ context.Context, uploadID string) (int64, bool, error) {
	for _, a := range r.assets {
		if a.UploadID == uploadID {
			return a.SizeBytes, true, nil
		}
	}
	return 0, false, nil
}

// fakeStorage models files on disk: src paths and stored keys.
type fakeStorage struct {
	src     map[string]bool
	files   map[string]time.Time
	adopted [][2]string
	deleted []string

	encoded        map[string]time.Time // asset id → mtime
	deletedEncoded []string
}

func (s *fakeStorage) DeleteEncoded(assetID string) error {
	s.deletedEncoded = append(s.deletedEncoded, assetID)
	delete(s.encoded, assetID)
	return nil
}

func (s *fakeStorage) EncodedDirs(context.Context) ([]app.StoredFile, error) {
	var out []app.StoredFile
	for id, at := range s.encoded {
		out = append(out, app.StoredFile{Key: id, ModTime: at})
	}
	return out, nil
}

func newStorage(src ...string) *fakeStorage {
	s := &fakeStorage{src: map[string]bool{}, files: map[string]time.Time{}}
	for _, p := range src {
		s.src[p] = true
	}
	return s
}

func (s *fakeStorage) Adopt(_ context.Context, src, key string) error {
	s.adopted = append(s.adopted, [2]string{src, key})
	if !s.src[src] {
		if _, ok := s.files[key]; ok {
			return nil
		}
		return errors.New("no source")
	}
	delete(s.src, src)
	s.files[key] = t0
	return nil
}

func (s *fakeStorage) Delete(_ context.Context, key string) error {
	s.deleted = append(s.deleted, key)
	delete(s.files, key)
	return nil
}

func (s *fakeStorage) List(_ context.Context, prefix string) ([]app.StoredFile, error) {
	var out []app.StoredFile
	for k, m := range s.files {
		out = append(out, app.StoredFile{Key: k, ModTime: m})
	}
	return out, nil
}

type fakeTitles map[string]bool

func (f fakeTitles) Exists(_ context.Context, id string) (bool, error) { return f[id], nil }

func freeGB(n int64) app.FreeSpace {
	return func(context.Context) (int64, error) { return n * gb, nil }
}

func newService(repo *fakeRepo, st app.Storage) *app.Service {
	return app.NewService(repo, st, fakeTitles{"t1": true}, freeGB(1000), limits, func() time.Time { return t0 })
}

func input(uploadID string) app.FinishInput {
	return app.FinishInput{UploadID: uploadID, TitleID: "t1", Filename: "Wesele.MOV", SrcPath: "/up/" + uploadID, By: "u1", Size: 5 * gb}
}

func TestService_BeforeCreateOrder(t *testing.T) {
	ctx := context.Background()
	off := app.NewService(&fakeRepo{}, nil, fakeTitles{"t1": true}, freeGB(1000), limits, time.Now)
	if off.Enabled() {
		t.Fatal("nil storage should disable uploads")
	}
	if err := off.BeforeCreate(ctx, "nope", "a.exe", 0); !errors.Is(err, domain.ErrUploadsDisabled) {
		t.Fatalf("disabled: %v", err)
	}
	s := newService(&fakeRepo{}, newStorage())
	if !s.Enabled() {
		t.Fatal("not enabled")
	}
	if err := s.BeforeCreate(ctx, "nope", "a.exe", 0); !errors.Is(err, domain.ErrUnknownTitle) {
		t.Fatalf("unknown title: %v", err)
	}
	if err := s.BeforeCreate(ctx, "t1", "a.mp4", 300*gb); !errors.Is(err, domain.ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	if err := s.BeforeCreate(ctx, "t1", "a.mp4", gb); err != nil {
		t.Fatalf("ok: %v", err)
	}
}

func TestService_FinishAdoptsAndInserts(t *testing.T) {
	repo, st := &fakeRepo{}, newStorage("/up/abc")
	if err := newService(repo, st).Finish(context.Background(), input("abc")); err != nil {
		t.Fatal(err)
	}
	if want := [2]string{"/up/abc", "originals/abc.mov"}; len(st.adopted) != 1 || st.adopted[0] != want {
		t.Fatalf("adopted = %v", st.adopted)
	}
	if len(repo.assets) != 1 {
		t.Fatalf("assets = %v", repo.assets)
	}
	a := repo.assets[0]
	if a.ID == "" || a.TitleID != "t1" || a.UploadedBy != "u1" || a.OriginalName != "Wesele.MOV" ||
		a.SizeBytes != 5*gb || a.State != domain.StateUploaded || a.OriginalKey != "originals/abc.mov" ||
		a.UploadID != "abc" || !a.CreatedAt.Equal(t0) {
		t.Fatalf("asset = %+v", a)
	}
}

func TestService_FinishTwiceIsNoop(t *testing.T) {
	repo, st := &fakeRepo{}, newStorage("/up/abc")
	s := newService(repo, st)
	for i := range 2 {
		if err := s.Finish(context.Background(), input("abc")); err != nil {
			t.Fatalf("finish %d: %v", i, err)
		}
	}
	if len(repo.assets) != 1 {
		t.Fatalf("assets = %d", len(repo.assets))
	}
}

func TestService_FinishRetryAfterRepoFailInserts(t *testing.T) {
	repo, st := &fakeRepo{insertErr: errors.New("db down")}, newStorage("/up/abc")
	s := newService(repo, st)
	if err := s.Finish(context.Background(), input("abc")); err == nil {
		t.Fatal("want error")
	}
	repo.insertErr = nil
	if err := s.Finish(context.Background(), input("abc")); err != nil {
		t.Fatal(err)
	}
	if len(repo.assets) != 1 || repo.assets[0].OriginalKey != "originals/abc.mov" {
		t.Fatalf("assets = %+v", repo.assets)
	}
}

func TestService_FinishSupersedesAndDeletesOld(t *testing.T) {
	repo := &fakeRepo{superseded: []domain.Asset{{ID: "old", OriginalKey: "originals/old.mp4"}}}
	st := newStorage("/up/abc")
	st.files["originals/old.mp4"] = t0
	if err := newService(repo, st).Finish(context.Background(), input("abc")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.deleted, []string{"originals/old.mp4"}) {
		t.Fatalf("deleted = %v", st.deleted)
	}
}

func TestService_FinishDeletesSupersededEncoded(t *testing.T) {
	repo := &fakeRepo{superseded: []domain.Asset{{ID: "old", OriginalKey: "originals/old.mp4", State: domain.StateEncoded}}}
	st := newStorage("/up/abc")
	if err := newService(repo, st).Finish(context.Background(), input("abc")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.deletedEncoded, []string{"old"}) {
		t.Fatalf("deleted encoded = %v", st.deletedEncoded)
	}
}

func TestService_SweepEncoded(t *testing.T) {
	old := t0.Add(-25 * time.Hour)
	repo := &fakeRepo{states: map[string]domain.AssetState{"live": domain.StateEncoded, "sup": domain.StateSuperseded, "fresh-sup": domain.StateSuperseded}}
	st := newStorage()
	st.encoded = map[string]time.Time{"live": old, "sup": old, "gone": old, "fresh-sup": t0.Add(-time.Hour)}
	n, err := newService(repo, st).SweepEncoded(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("SweepEncoded = %d, %v", n, err)
	}
	slices.Sort(st.deletedEncoded)
	if !slices.Equal(st.deletedEncoded, []string{"gone", "sup"}) {
		t.Fatalf("deleted = %v", st.deletedEncoded)
	}
}

func TestService_FinishRepoFailKeepsOld(t *testing.T) {
	repo := &fakeRepo{insertErr: errors.New("db down"), superseded: []domain.Asset{{OriginalKey: "originals/old.mp4"}}}
	st := newStorage("/up/abc")
	if err := newService(repo, st).Finish(context.Background(), input("abc")); err == nil {
		t.Fatal("want error")
	}
	if len(st.deleted) != 0 {
		t.Fatalf("deleted = %v", st.deleted)
	}
}

func TestService_SweepOriginals(t *testing.T) {
	repo := &fakeRepo{known: map[string]bool{"originals/a": true}}
	st := newStorage()
	st.files["originals/a"] = t0.Add(-48 * time.Hour)
	st.files["originals/b"] = t0.Add(-25 * time.Hour)
	st.files["originals/c"] = t0.Add(-1 * time.Hour)
	n, err := newService(repo, st).SweepOriginals(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("SweepOriginals = %d, %v", n, err)
	}
	if !slices.Equal(st.deleted, []string{"originals/b"}) {
		t.Fatalf("deleted = %v", st.deleted)
	}
}
