package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	mediaapp "github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/config"
)

type fakeReencoder struct {
	titles map[string]string // slug → id
	errs   map[string]error  // id → Reencode error
	done   []string
}

func (f *fakeReencoder) TitleBySlug(_ context.Context, slug string) (string, error) {
	return f.titles[slug], nil
}

func (f *fakeReencoder) PlayingTitles(context.Context) ([]mediaapp.TitleRef, error) {
	return []mediaapp.TitleRef{{ID: "t-dziady", Slug: "dziady"}, {ID: "t-kordian", Slug: "kordian"}, {ID: "t-wesele", Slug: "wesele"}}, nil
}

func (f *fakeReencoder) Reencode(_ context.Context, id string) (domain.Asset, error) {
	if err := f.errs[id]; err != nil {
		return domain.Asset{}, err
	}
	f.done = append(f.done, id)
	return domain.Asset{ID: "new-" + id}, nil
}

func TestReencode_Usage(t *testing.T) {
	for _, args := range [][]string{nil, {"a", "b"}, {"--every"}} {
		if err := reencode(context.Background(), &fakeReencoder{}, args, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestReencode_OneTitle(t *testing.T) {
	f := &fakeReencoder{titles: map[string]string{"wesele": "t-wesele"}}
	var out bytes.Buffer
	if err := reencode(context.Background(), f, []string{"wesele"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "reencode wesele: queued new-t-wesele\n" {
		t.Fatalf("out = %q", out.String())
	}
	if err := reencode(context.Background(), f, []string{"nope"}, &out); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("unknown slug: %v", err)
	}
}

func TestReencode_All(t *testing.T) {
	f := &fakeReencoder{errs: map[string]error{"t-dziady": mediaapp.ErrBusy, "t-kordian": errors.New("link: no such file")}}
	var out bytes.Buffer
	err := reencode(context.Background(), f, []string{"--all"}, &out)
	if err == nil || !strings.Contains(err.Error(), "1 title") {
		t.Fatalf("err = %v, want 1 title failed", err)
	}
	got := out.String()
	for _, want := range []string{"skip dziady: a newer recording is still processing", "error kordian: link: no such file", "reencode wesele: queued new-t-wesele"} {
		if !strings.Contains(got, want) {
			t.Errorf("out lacks %q:\n%s", want, got)
		}
	}
	if len(f.done) != 1 || f.done[0] != "t-wesele" {
		t.Errorf("done = %v", f.done)
	}
}

func TestRunMediaReencode_NeedsStorageDir(t *testing.T) {
	err := runMediaReencode(env{ctx: context.Background(), cfg: config.Config{}, args: []string{"wesele"}, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}})
	if err == nil || !strings.Contains(err.Error(), "storage_dir") {
		t.Fatalf("err = %v", err)
	}
}
