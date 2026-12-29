package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/akarso/vod/internal/media/adapters/postgres"
	"github.com/akarso/vod/internal/media/domain"
)

const vtt3 = "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nTrzy\n"

// body is the asset's subtitles in lang; "" when it has none.
func body(t *testing.T, pool *pgxpool.Pool, assetID, lang string) string {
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

// watchedWithCopy: a is ready (watched) with pl subtitles; b is its
// reencode, queued, holding a copy of them.
func watchedWithCopy(t *testing.T) (*postgres.Repo, *postgres.Jobs, *pgxpool.Pool, domain.Asset, domain.Asset) {
	t.Helper()
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	c := claim(t, js)
	if _, err := readyIn(ctx, js, c.Job.ID, c.Token, 1); err != nil {
		t.Fatal(err)
	}
	b := asset(a.TitleID, "up-re", t0.Add(time.Minute))
	if _, _, err := r.InsertCopy(ctx, b, a.ID); err != nil {
		t.Fatal(err)
	}
	return r, js, pool, a, b
}

// A fix or a delete on the watched recording reaches the newer one holding
// a copy, which packages it when it gets there.
func TestRepo_ChangeOnWatchedReachesItsCopy(t *testing.T) {
	r, _, pool, a, b := watchedWithCopy(t)
	ctx := context.Background()
	revB := rev(t, pool, b.ID)
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt1), ""); err != nil {
		t.Fatal(err)
	}
	if got := body(t, pool, b.ID, "pl"); got != vtt1 {
		t.Errorf("newer pl = %q, want the fix", got)
	}
	if rev(t, pool, b.ID) != revB+1 {
		t.Errorf("newer rev = %d, want %d", rev(t, pool, b.ID), revB+1)
	}
	if got := kinds(t, pool, b.ID); !equal(got, []string{"queued/encode"}) {
		t.Errorf("newer jobs = %v", got)
	}
	if infos, err := r.Subtitles(ctx, b.ID); err != nil || len(infos) != 1 || infos[0].CopiedFrom != a.ID {
		t.Errorf("newer infos = %+v, %v; want copied from the watched", infos, err)
	}
	if _, err := r.DeleteSubtitle(ctx, a.ID, "pl"); err != nil {
		t.Fatal(err)
	}
	if got := body(t, pool, b.ID, "pl"); got != "" {
		t.Errorf("newer pl after delete = %q", got)
	}
}

// A language added to the watched recording during a reencode is not
// lost when the reencode takes over.
func TestRepo_NewLanguageOnWatchedReachesItsCopy(t *testing.T) {
	r, _, pool, a, b := watchedWithCopy(t)
	if _, err := r.SetSubtitle(context.Background(), a.ID, "en", parsed(t, vtt1), ""); err != nil {
		t.Fatal(err)
	}
	if got := body(t, pool, b.ID, "en"); got != vtt1 {
		t.Errorf("newer en = %q, want the added language", got)
	}
}

// Subtitles the newer recording got on its own are never touched.
func TestRepo_ChangeOnWatchedKeepsNewerOwn(t *testing.T) {
	r, _, pool, a, b := watchedWithCopy(t)
	ctx := context.Background()
	if _, err := r.SetSubtitle(ctx, b.ID, "en", parsed(t, vtt1), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetSubtitle(ctx, a.ID, "en", parsed(t, vtt3), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DeleteSubtitle(ctx, a.ID, "en"); err != nil {
		t.Fatal(err)
	}
	if got := body(t, pool, b.ID, "en"); got != vtt1 {
		t.Errorf("newer en = %q, want its own", got)
	}
	// replacing the copy makes it the newer one's own
	if _, err := r.SetSubtitle(ctx, b.ID, "pl", parsed(t, vtt3), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt1), ""); err != nil {
		t.Fatal(err)
	}
	if got := body(t, pool, b.ID, "pl"); got != vtt3 {
		t.Errorf("newer pl = %q, want its own", got)
	}
}

// Subtitles running past the newer recording's end are not copied to it:
// its packaging would fail long after the edit.
func TestRepo_ChangeOnWatchedSkipsTooLongForCopy(t *testing.T) {
	r, _, pool, a, b := watchedWithCopy(t)
	if _, err := pool.Exec(context.Background(), `UPDATE assets SET duration_ms = 2000 WHERE id = $1`, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetSubtitle(context.Background(), a.ID, "en", parsed(t, vtt2), ""); err != nil { // to 4 s
		t.Fatal(err)
	}
	if got := body(t, pool, a.ID, "en"); got != vtt2 {
		t.Errorf("watched en = %q", got)
	}
	if got := body(t, pool, b.ID, "en"); got != "" {
		t.Errorf("newer en = %q, want none (too long for it)", got)
	}
}

// A replaced copy is left as it was.
func TestRepo_ChangeOnWatchedSkipsReplacedCopy(t *testing.T) {
	r, _, pool, a, b := watchedWithCopy(t)
	ctx := context.Background()
	if _, _, err := r.Insert(ctx, asset(a.TitleID, "up-3", t0.Add(2*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, pool, b.ID); st != domain.StateSuperseded {
		t.Fatalf("b = %s", st)
	}
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt1), ""); err != nil {
		t.Fatal(err)
	}
	if got := body(t, pool, b.ID, "pl"); got != vtt2 {
		t.Errorf("replaced pl = %q, want untouched", got)
	}
}

// A copy being packaged when the fix lands is packaged again once ready.
func TestRepo_ChangeOnWatchedDuringCopyPackaging(t *testing.T) {
	r, js, pool, a, b := watchedWithCopy(t)
	ctx := context.Background()
	c := claim(t, js)
	if c.Asset.ID != b.ID {
		t.Fatalf("claimed %s, want the copy", c.Asset.ID)
	}
	if _, err := js.MarkEncoded(ctx, c.Job.ID, c.Token, encodeRes); err != nil {
		t.Fatal(err)
	}
	_, n, err := js.Subtitles(ctx, c.Job.ID, c.Token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt1), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := readyIn(ctx, js, c.Job.ID, c.Token, n); err != nil {
		t.Fatal(err)
	}
	if got := kinds(t, pool, b.ID); !equal(got, []string{"succeeded/encode", "queued/repack"}) {
		t.Errorf("copy's jobs = %v, want a repack for the fix", got)
	}
}

// A fix too long for the newer recording leaves its copy as it was, and
// says so: the copy is behind. A later fix that fits catches it up.
func TestRepo_ChangeOnWatchedTooLongMarksCopyBehind(t *testing.T) {
	r, _, pool, a, b := watchedWithCopy(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE assets SET duration_ms = 4000 WHERE id = $1`, b.ID); err != nil {
		t.Fatal(err)
	}
	const long = "WEBVTT\n\n00:00:05.000 --> 00:00:06.000\nZa długie\n"
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, long), ""); err != nil {
		t.Fatal(err)
	}
	if got := body(t, pool, b.ID, "pl"); got != vtt2 {
		t.Errorf("newer pl = %q, want the old copy", got)
	}
	if infos, _ := r.Subtitles(ctx, b.ID); len(infos) != 1 || !infos[0].Behind || infos[0].CopiedFrom != a.ID {
		t.Errorf("newer infos = %+v, want a copy marked behind", infos)
	}
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt1), ""); err != nil {
		t.Fatal(err)
	}
	if infos, _ := r.Subtitles(ctx, b.ID); len(infos) != 1 || infos[0].Behind || body(t, pool, b.ID, "pl") != vtt1 {
		t.Errorf("after a fix that fits: %+v", infos)
	}
}

// Deleting the watched recording's only copied language ends the link:
// a later upload there does not reach the newer one (the panel warns that
// it lacks the language).
func TestRepo_DeleteThenUploadOnWatchedEndsLink(t *testing.T) {
	r, _, pool, a, b := watchedWithCopy(t)
	ctx := context.Background()
	if _, err := r.DeleteSubtitle(ctx, a.ID, "pl"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt1), ""); err != nil {
		t.Fatal(err)
	}
	if got := body(t, pool, b.ID, "pl"); got != "" {
		t.Errorf("newer pl = %q, want none", got)
	}
}
