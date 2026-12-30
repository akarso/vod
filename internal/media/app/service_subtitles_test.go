package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

// The fake's changes are live (a repack of the ready recording queued)
// when r.live says so.
func (r *fakeRepo) SetSubtitle(_ context.Context, assetID, lang string, p domain.ParsedSubtitles, _ string) (bool, error) {
	r.stored = append(r.stored, assetID+"/"+lang)
	if r.subs == nil {
		r.subs = map[string][]domain.SubtitleInfo{}
	}
	r.subs[assetID] = append(r.subs[assetID], domain.SubtitleInfo{Lang: lang, Cues: p.Cues})
	return r.live, nil
}

func (r *fakeRepo) DeleteSubtitle(_ context.Context, assetID, lang string) (bool, error) {
	r.stored = append(r.stored, "-"+assetID+"/"+lang)
	return r.live, nil
}

func (r *fakeRepo) CopySubtitles(_ context.Context, toAssetID, _ string) (int, bool, error) {
	if !r.older[toAssetID] {
		return 0, false, nil
	}
	r.stored = append(r.stored, "copy "+toAssetID)
	return 2, r.live, nil
}

func (r *fakeRepo) Subtitles(_ context.Context, assetID string) ([]domain.SubtitleInfo, error) {
	return r.subs[assetID], nil
}

func (r *fakeRepo) HasOlderSubtitles(_ context.Context, assetID string) (bool, error) {
	return r.older[assetID], nil
}

const vttOK = "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nRaz\n"

// subsRepo: a9 superseded, a0 ready (viewers watch it), a1 the newest, processing.
func subsRepo() *fakeRepo {
	return &fakeRepo{assets: []domain.Asset{
		{ID: "a9", TitleID: "t1", State: domain.StateSuperseded, CreatedAt: t0.Add(-72 * time.Hour)},
		{ID: "a0", TitleID: "t1", State: domain.StateReady, DurationMS: 60_000, CreatedAt: t0.Add(-48 * time.Hour)},
		{ID: "a1", TitleID: "t1", State: domain.StateUploaded, CreatedAt: t0},
	}}
}

func subsService(repo *fakeRepo) *app.Service {
	return newService(repo, newStorage()).WithSubtitleLangs([]string{"pl", "en"})
}

func TestService_UploadSubtitlesToCurrent(t *testing.T) {
	repo := subsRepo()
	if _, err := subsService(repo).UploadSubtitles(context.Background(), "t1", "a1", "pl", []byte(vttOK), "u1"); err != nil {
		t.Fatal(err)
	}
	if len(repo.stored) != 1 || repo.stored[0] != "a1/pl" {
		t.Fatalf("stored = %v", repo.stored)
	}
}

func TestService_UploadSubtitlesToPlaying(t *testing.T) {
	repo := subsRepo()
	if _, err := subsService(repo).UploadSubtitles(context.Background(), "t1", "a0", "en", []byte(vttOK), "u1"); err != nil {
		t.Fatal(err)
	}
	if len(repo.stored) != 1 || repo.stored[0] != "a0/en" {
		t.Fatalf("stored = %v", repo.stored)
	}
}

func TestService_UploadSubtitlesOtherAssetRefused(t *testing.T) {
	repo := subsRepo()
	svc := subsService(repo)
	for _, id := range []string{"a9", "nope"} {
		if _, err := svc.UploadSubtitles(context.Background(), "t1", id, "pl", []byte(vttOK), ""); !errors.Is(err, domain.ErrJobState) {
			t.Errorf("asset %s: err = %v, want ErrJobState", id, err)
		}
	}
	if _, err := svc.DeleteSubtitles(context.Background(), "t2", "a1", "pl"); !errors.Is(err, domain.ErrJobState) {
		t.Errorf("another title's asset: err = %v", err)
	}
	if len(repo.stored) != 0 {
		t.Fatalf("stored = %v", repo.stored)
	}
}

func TestService_UploadSubtitlesBadLang(t *testing.T) {
	repo := subsRepo()
	if _, err := subsService(repo).UploadSubtitles(context.Background(), "t1", "a1", "de", []byte(vttOK), ""); !errors.Is(err, app.ErrSubtitleLang) {
		t.Fatalf("err = %v", err)
	}
	if len(repo.stored) != 0 {
		t.Fatalf("stored = %v", repo.stored)
	}
}

func TestService_UploadSubtitlesTooLong(t *testing.T) {
	repo := subsRepo()
	long := "WEBVTT\n\n00:01:00.000 --> 00:01:02.000\nZa długo\n" // a0 lasts 60 s
	_, err := subsService(repo).UploadSubtitles(context.Background(), "t1", "a0", "pl", []byte(long), "")
	var se *domain.SubtitleError
	if !errors.As(err, &se) || se.Code != domain.SubTooLong || se.Line != 3 {
		t.Fatalf("err = %v", err)
	}
	if _, err := subsService(repo).UploadSubtitles(context.Background(), "t1", "a1", "pl", []byte("nope"), ""); !errors.As(err, &se) || se.Code != domain.SubHeader {
		t.Fatalf("bad file: err = %v", err)
	}
	if len(repo.stored) != 0 {
		t.Fatalf("stored = %v", repo.stored)
	}
}

func TestService_CopySubtitles(t *testing.T) {
	repo := subsRepo()
	repo.older = map[string]bool{"a1": true}
	svc := subsService(repo)
	if _, err := svc.CopySubtitles(context.Background(), "t1", "a1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CopySubtitles(context.Background(), "t1", "a0", ""); !errors.Is(err, domain.ErrJobState) {
		t.Fatalf("nothing to copy: err = %v", err)
	}
}

func TestService_StatusSubtitles(t *testing.T) {
	repo := subsRepo()
	repo.subs = map[string][]domain.SubtitleInfo{"a0": {{Lang: "pl", Cues: 3}}}
	repo.older = map[string]bool{"a1": true}
	rs, err := subsService(repo).Status(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rs.Subtitles) != 0 || !rs.CanCopy {
		t.Errorf("current: subtitles %v, can copy %v", rs.Subtitles, rs.CanCopy)
	}
	if len(rs.PlayingSubtitles) != 1 || rs.PlayingSubtitles[0].Lang != "pl" || rs.CanCopyPlaying {
		t.Errorf("playing: subtitles %v, can copy %v", rs.PlayingSubtitles, rs.CanCopyPlaying)
	}
}

// A site locale the packager mapping does not know gets no subtitles:
// its track would be mislabelled and fail the stream check.
func TestService_SubtitleLangsOnlyKnown(t *testing.T) {
	repo := subsRepo()
	svc := newService(repo, newStorage()).WithSubtitleLangs([]string{"pl", "uk", "en"})
	if got := svc.SubtitleLangs(); len(got) != 2 || got[0] != "pl" || got[1] != "en" {
		t.Fatalf("SubtitleLangs = %v", got)
	}
	if _, err := svc.UploadSubtitles(context.Background(), "t1", "a1", "uk", []byte(vttOK), ""); !errors.Is(err, app.ErrSubtitleLang) {
		t.Fatalf("uk: err = %v", err)
	}
}

// The service passes on whether the repository queued a repack of the
// ready recording.
func TestService_SubtitleChangesReportLive(t *testing.T) {
	repo := subsRepo()
	repo.live = true
	repo.older = map[string]bool{"a0": true}
	svc := subsService(repo)
	ctx := context.Background()
	if live, err := svc.UploadSubtitles(ctx, "t1", "a0", "pl", []byte(vttOK), ""); err != nil || !live {
		t.Errorf("upload = %v, %v", live, err)
	}
	if live, err := svc.DeleteSubtitles(ctx, "t1", "a0", "pl"); err != nil || !live {
		t.Errorf("delete = %v, %v", live, err)
	}
	if live, err := svc.CopySubtitles(ctx, "t1", "a0", ""); err != nil || !live {
		t.Errorf("copy = %v, %v", live, err)
	}
	repo.live = false
	if live, err := svc.UploadSubtitles(ctx, "t1", "a1", "pl", []byte(vttOK), ""); err != nil || live {
		t.Errorf("upload to the processing one = %v, %v", live, err)
	}
}

func (r *fakeRepo) HeldStreamDirs(context.Context, time.Duration) ([]app.HeldDir, error) {
	return r.held, nil
}
