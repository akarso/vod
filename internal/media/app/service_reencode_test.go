package app_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

func (s *fakeStorage) Link(_ context.Context, src, dst string) error {
	if _, ok := s.files[src]; !ok {
		return errors.New("no source")
	}
	s.files[dst] = t0
	return nil
}

func (r *fakeRepo) InsertCopy(ctx context.Context, a domain.Asset, from string) (bool, []domain.Asset, error) {
	r.copiedFrom = from
	return r.Insert(ctx, a)
}

func (r *fakeRepo) TitleBySlug(context.Context, string) (string, error) { return "t1", nil }
func (r *fakeRepo) PlayingTitles(context.Context) ([]app.TitleRef, error) {
	return []app.TitleRef{{ID: "t1", Slug: "wesele"}}, nil
}

// reencodeRepo: a0 ready (viewers watch it), a1 a newer upload whose job is j.
func reencodeRepo(j *domain.Job) *fakeRepo {
	a0 := domain.Asset{ID: "a0", TitleID: "t1", State: domain.StateReady, OriginalKey: "originals/u0.mov", OriginalName: "Wesele.MOV", SizeBytes: 5 * gb, UploadID: "u0", CreatedAt: t0.Add(-48 * time.Hour)}
	a1 := domain.Asset{ID: "a1", TitleID: "t1", State: domain.StateUploaded, OriginalKey: "originals/u1.mov", UploadID: "u1", CreatedAt: t0.Add(-time.Hour)}
	return &fakeRepo{assets: []domain.Asset{a0, a1}, jobs: map[string]*domain.Job{"a1": j}, superseded: []domain.Asset{a1}}
}

func TestService_ReencodeUsesPlaying(t *testing.T) {
	repo := reencodeRepo(&domain.Job{State: domain.JobFailed})
	st := newStorage()
	st.files["originals/u0.mov"], st.files["originals/u1.mov"] = t0, t0
	a, err := newService(repo, st).Reencode(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	if repo.copiedFrom != "a0" || a.State != domain.StateUploaded || a.OriginalName != "Wesele.MOV" || a.SizeBytes != 5*gb || a.UploadedBy != "" {
		t.Fatalf("new asset = %+v, copied from %q", a, repo.copiedFrom)
	}
	if !strings.HasPrefix(a.OriginalKey, "originals/") || !strings.HasSuffix(a.OriginalKey, ".mov") || a.OriginalKey == "originals/u0.mov" || a.UploadID == "u0" {
		t.Fatalf("key %q, upload id %q", a.OriginalKey, a.UploadID)
	}
	if _, ok := st.files[a.OriginalKey]; !ok {
		t.Fatal("no link under the new key")
	}
	if !slices.Contains(st.deleted, "originals/u1.mov") || !slices.Contains(st.deletedEncoded, "a1") || slices.Contains(st.deleted, "originals/u0.mov") {
		t.Fatalf("deleted %v, encoded %v; want only the superseded a1's files", st.deleted, st.deletedEncoded)
	}
}

func TestService_ReencodeBusy(t *testing.T) {
	for _, js := range []domain.JobState{domain.JobQueued, domain.JobRunning} {
		repo := reencodeRepo(&domain.Job{State: js})
		st := newStorage()
		st.files["originals/u0.mov"] = t0
		if _, err := newService(repo, st).Reencode(context.Background(), "t1"); !errors.Is(err, app.ErrBusy) {
			t.Errorf("%s: err = %v, want ErrBusy", js, err)
		}
		if len(st.files) != 1 || repo.copiedFrom != "" {
			t.Errorf("%s: files %v, inserted from %q", js, st.files, repo.copiedFrom)
		}
	}
}

func TestService_ReencodeNothingPlaying(t *testing.T) {
	repo := &fakeRepo{assets: []domain.Asset{{ID: "a1", TitleID: "t1", State: domain.StateUploaded}}}
	if _, err := newService(repo, newStorage()).Reencode(context.Background(), "t1"); !errors.Is(err, app.ErrNothingPlaying) {
		t.Fatalf("err = %v", err)
	}
}

func TestService_ReencodeInsertFailRemovesLink(t *testing.T) {
	repo := reencodeRepo(&domain.Job{State: domain.JobFailed})
	repo.insertErr = errors.New("db down")
	st := newStorage()
	st.files["originals/u0.mov"] = t0
	if _, err := newService(repo, st).Reencode(context.Background(), "t1"); err == nil {
		t.Fatal("no error")
	}
	if len(st.files) != 1 {
		t.Fatalf("files = %v, want the link removed", st.files)
	}
}
