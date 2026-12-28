package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

func TestRepo_InsertCopy(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	if err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	c := claim(t, js) // the repack: done, so the next job is the new asset's
	if _, err := js.Ready(ctx, c.Job.ID, c.Token, 1); err != nil {
		t.Fatal(err)
	}
	b := asset(a.TitleID, "up-re", t0.Add(time.Minute))
	b.OriginalKey = "originals/up-re.mov"
	inserted, sup, err := r.InsertCopy(ctx, b, a.ID)
	if err != nil || !inserted || len(sup) != 0 {
		t.Fatalf("InsertCopy = %v, %v, %v", inserted, sup, err)
	}
	if st := stateOf(t, pool, a.ID); st != domain.StateReady {
		t.Fatalf("source = %s, want still ready", st)
	}
	if infos, _ := r.Subtitles(ctx, b.ID); len(infos) != 1 || infos[0].Lang != "pl" {
		t.Fatalf("copied = %+v", infos)
	}
	if rev(t, pool, b.ID) != 1 {
		t.Errorf("rev = %d, want 1", rev(t, pool, b.ID))
	}
	if got := kinds(t, pool, b.ID); !equal(got, []string{"queued/encode"}) {
		t.Errorf("new asset's jobs = %v", got)
	}
}

func TestRepo_TitleBySlugAndPlayingTitles(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	uploaded(t, r, pool, "dziady") // not ready
	mustTitle(t, pool, "kordian")  // no recording
	if id, err := r.TitleBySlug(ctx, "wesele"); err != nil || id != a.TitleID {
		t.Fatalf("TitleBySlug = %q, %v", id, err)
	}
	if id, err := r.TitleBySlug(ctx, "nope"); err != nil || id != "" {
		t.Fatalf("unknown slug = %q, %v", id, err)
	}
	got, err := r.PlayingTitles(ctx)
	if err != nil || len(got) != 1 || got[0] != (app.TitleRef{ID: a.TitleID, Slug: "wesele"}) {
		t.Fatalf("PlayingTitles = %+v, %v", got, err)
	}
}

// body is the asset's subtitles in lang; "" when it has none.
func body(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, assetID, lang string) string {
	t.Helper()
	var b string
	err := pool.QueryRow(context.Background(), `SELECT body FROM asset_subtitles WHERE asset_id = $1 AND lang = $2`, assetID, lang).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A fix on the watched recording reaches a newer one that holds a copy of
// those subtitles (reencode, copy button); subtitles the newer one got on
// its own are left alone.
func TestRepo_FixOnWatchedReachesItsCopy(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	for _, l := range []string{"pl", "en"} {
		if err := r.SetSubtitle(ctx, a.ID, l, parsed(t, vtt2), ""); err != nil {
			t.Fatal(err)
		}
	}
	c := claim(t, js)
	if _, err := js.Ready(ctx, c.Job.ID, c.Token, 2); err != nil {
		t.Fatal(err)
	}
	b := asset(a.TitleID, "up-re", t0.Add(time.Minute))
	b.OriginalKey = "originals/up-re.mov"
	if _, _, err := r.InsertCopy(ctx, b, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.SetSubtitle(ctx, b.ID, "en", parsed(t, vtt1), ""); err != nil { // its own
		t.Fatal(err)
	}
	revB := rev(t, pool, b.ID)

	const vtt3 = "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nTrzy\n"
	if err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt1), ""); err != nil {
		t.Fatal(err)
	}
	if err := r.SetSubtitle(ctx, a.ID, "en", parsed(t, vtt3), ""); err != nil {
		t.Fatal(err)
	}
	if got := body(t, pool, b.ID, "pl"); got != vtt1 {
		t.Errorf("newer pl = %q, want the fix", got)
	}
	if got := body(t, pool, b.ID, "en"); got != vtt1 {
		t.Errorf("newer en = %q, want its own kept", got)
	}
	if rev(t, pool, b.ID) != revB+1 {
		t.Errorf("newer rev = %d, want %d", rev(t, pool, b.ID), revB+1)
	}
	if got := kinds(t, pool, b.ID); !equal(got, []string{"queued/encode"}) {
		t.Errorf("newer jobs = %v (it packages the subtitles when it gets there)", got)
	}

	if err := r.DeleteSubtitle(ctx, a.ID, "pl"); err != nil {
		t.Fatal(err)
	}
	if got := body(t, pool, b.ID, "pl"); got != "" {
		t.Errorf("newer pl after delete = %q", got)
	}
}
