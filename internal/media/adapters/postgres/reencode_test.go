package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

func TestRepo_InsertCopy(t *testing.T) {
	r, js, pool := newJobs(t)
	ctx := context.Background()
	a := uploaded(t, r, pool, "wesele")
	toReady(t, js)
	if _, err := r.SetSubtitle(ctx, a.ID, "pl", parsed(t, vtt2), ""); err != nil {
		t.Fatal(err)
	}
	c := claim(t, js) // the repack: done, so the next job is the new asset's
	if _, err := readyIn(ctx, js, c.Job.ID, c.Token, 1); err != nil {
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
