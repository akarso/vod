package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/akarso/vod/internal/entitlement/app"
)

type fakeRepo struct {
	valid, free bool
	err         error
	granted     int
}

func (f *fakeRepo) GrantFreeIfFree(context.Context, string, string) error { f.granted++; return f.err }
func (f *fakeRepo) Valid(context.Context, string, string, time.Time) (bool, error) {
	return f.valid, f.err
}
func (f *fakeRepo) TitleFree(context.Context, string) (bool, error) { return f.free, f.err }

// MayWatch is a held right or a free title, and never writes.
func TestMayWatch_RightOrFree(t *testing.T) {
	for _, c := range []struct {
		valid, free, want bool
	}{{false, false, false}, {true, false, true}, {false, true, true}} {
		f := &fakeRepo{valid: c.valid, free: c.free}
		ok, err := app.NewService(f, time.Now).MayWatch(context.Background(), "aaaaaaaa-0000-0000-0000-000000000001", "t")
		if err != nil || ok != c.want || f.granted != 0 {
			t.Fatalf("%+v: %v, %v, granted %d", c, ok, err, f.granted)
		}
	}
	f := &fakeRepo{err: errors.New("db")}
	if _, err := app.NewService(f, time.Now).MayWatch(context.Background(), "aaaaaaaa-0000-0000-0000-000000000001", "t"); err == nil {
		t.Fatal("error swallowed")
	}
}
