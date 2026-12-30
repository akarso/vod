package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/adapters/postgres"
	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

func TestJobs_RepackOfReadyKeepsItReady(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	before := eventTypes(t, pool)
	c := claim(t, js)
	if c.Asset.State != domain.StateReady || len(c.Renditions) != 2 {
		t.Fatalf("Claim = %+v", c)
	}
	res, err := readyIn(ctx, js, c.Job.ID, c.Token, 1)
	if err != nil || res.Superseded || len(res.Replaced) != 0 {
		t.Fatalf("Ready = %+v, %v", res, err)
	}
	if st := stateOf(t, pool, a.ID); st != domain.StateReady {
		t.Fatalf("asset = %s", st)
	}
	if got := kinds(t, pool, a.ID); !equal(got, []string{"succeeded/encode", "succeeded/repack"}) {
		t.Errorf("jobs = %v", got)
	}
	after := eventTypes(t, pool)
	if after[postgres.EventAssetReady] != before[postgres.EventAssetReady] {
		t.Errorf("a repack emitted AssetReady")
	}
	if after[postgres.EventEncodingCompleted] != before[postgres.EventEncodingCompleted]+1 {
		t.Errorf("EncodingCompleted: %d → %d", before[postgres.EventEncodingCompleted], after[postgres.EventEncodingCompleted])
	}
}

func TestJobs_ReadyRequeuesOnSubtitlesChange(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	c := claim(t, js)
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	subs, n, err := js.Subtitles(ctx, c.Job.ID, c.Token)
	if err != nil || len(subs) != 0 || n != 0 {
		t.Fatalf("Subtitles = %v, %d, %v", subs, n, err)
	}
	// the editor changes them while the encoder packages
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := readyIn(ctx, js, c.Job.ID, c.Token, n); err != nil {
		t.Fatal(err)
	}
	if got := kinds(t, pool, a.ID); !equal(got, []string{"succeeded/encode", "queued/repack"}) {
		t.Fatalf("jobs = %v, want a repack for the newer subtitles", got)
	}
	// that repack packages rev 1: nothing more is queued
	c2 := claim(t, js)
	if _, n2, err := js.Subtitles(ctx, c2.Job.ID, c2.Token); err != nil || n2 != 1 {
		t.Fatalf("rev = %d, %v", n2, err)
	}
	if _, err := readyIn(ctx, js, c2.Job.ID, c2.Token, 1); err != nil {
		t.Fatal(err)
	}
	if got := kinds(t, pool, a.ID); !equal(got, []string{"succeeded/encode", "succeeded/repack"}) {
		t.Fatalf("jobs = %v", got)
	}
}

func TestJobs_ReadyCancelsRepackOfReplaced(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	old := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	next := asset(old.TitleID, "up-2", t0.Add(time.Minute))
	if _, _, err := r.Insert(ctx, next); err != nil {
		t.Fatal(err)
	}
	c := claim(t, js) // the new upload's encode
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetSubtitle(ctx, old.ID, "pl", parsed(t, vtt2), ""); err != nil { // repack queued for the old one
		t.Fatal(err)
	}
	failedBefore := eventTypes(t, pool)[postgres.EventEncodingFailed]
	if _, err := readyIn(ctx, js, c.Job.ID, c.Token, 0); err != nil {
		t.Fatal(err)
	}
	if got := kinds(t, pool, old.ID); !equal(got, []string{"succeeded/encode", "cancelled/repack"}) {
		t.Fatalf("old asset's jobs = %v, want its repack cancelled", got)
	}
	if n := eventTypes(t, pool)[postgres.EventEncodingFailed]; n != failedBefore+1 {
		t.Errorf("EncodingFailed events %d → %d", failedBefore, n)
	}
}

func TestJobs_SubtitlesReturnsBodiesAndRev(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	for _, l := range []string{"pl", "en"} {
		if _, err := r.SetSubtitle(ctx, a.ID, l, parsed(t, vtt2), ""); err != nil {
			t.Fatal(err)
		}
	}
	c := claim(t, js)
	subs, n, err := js.Subtitles(ctx, c.Job.ID, c.Token)
	if err != nil || n != 2 || len(subs) != 2 || subs[0].Lang != "en" || subs[1].Lang != "pl" || subs[1].LastEndMS != 4000 || subs[1].Body != vtt2 {
		t.Fatalf("Subtitles = %+v, %d, %v", subs, n, err)
	}
	if _, _, err := js.Subtitles(ctx, c.Job.ID, "00000000-0000-0000-0000-000000000000"); !errors.Is(err, app.ErrLeaseLost) {
		t.Fatalf("wrong token: %v", err)
	}
}

func TestRepo_RetryRepackOfReady(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	if err := r.Retry(ctx, a.ID, ""); !errors.Is(err, domain.ErrJobState) {
		t.Fatalf("Retry after a succeeded job = %v", err)
	}
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	c := claim(t, js)
	if err := js.Fail(ctx, c.Job.ID, c.Token, domain.CodePackaging, "x"); err != nil {
		t.Fatal(err)
	}
	if err := r.Retry(ctx, a.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := kinds(t, pool, a.ID); !equal(got, []string{"succeeded/encode", "failed/repack", "queued/repack"}) {
		t.Fatalf("jobs = %v", got)
	}
}
