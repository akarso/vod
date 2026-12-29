package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/akarso/vod/internal/playback/app"
	"github.com/akarso/vod/internal/playback/domain"
)

const (
	acc   = "aaaaaaaa-0000-0000-0000-000000000001"
	other = "aaaaaaaa-0000-0000-0000-000000000002"
	title = "bbbbbbbb-0000-0000-0000-000000000001"
	rec   = "cccccccc-0000-0000-0000-000000000001"
)

type fakeSessions struct{ all []domain.Session }

func (f *fakeSessions) Create(_ context.Context, s domain.Session) error {
	f.all = append(f.all, s)
	return nil
}

func (f *fakeSessions) Get(_ context.Context, id string) (*domain.Session, error) {
	for _, s := range f.all {
		if s.ID == id {
			return &s, nil
		}
	}
	return nil, nil
}

func (f *fakeSessions) CountSince(_ context.Context, account string, since time.Time) (int, error) {
	n := 0
	for _, s := range f.all {
		if s.AccountID == account && !s.CreatedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

type fakeRecordings struct{ playing, state string }

func (f fakeRecordings) Playing(context.Context, string) (string, error) { return f.playing, nil }
func (f fakeRecordings) State(context.Context, string) (string, string, error) {
	return f.state, title, nil
}

type fakeSigner struct{}

func (fakeSigner) Sign(sid, asset, dir string, now time.Time) (app.StreamURL, error) {
	return app.StreamURL{Base: "/stream/" + now.Format("150405") + "/" + sid + "/" + asset + "/" + dir + "/", TTL: 10 * time.Minute}, nil
}

var t0 = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

func newSvc(ss *fakeSessions, r fakeRecordings, now *time.Time) *app.Service {
	return app.NewService(ss, r, fakeSigner{}, func() time.Time { return *now })
}

func addSessions(ss *fakeSessions, n int, at time.Time) {
	for range n {
		ss.all = append(ss.all, domain.Session{ID: domain.NewSessionID(), Kind: domain.KindPreview, AccountID: acc, TitleID: title, AssetID: rec, StreamDir: "stream", CreatedAt: at})
	}
}

func TestStartPreview(t *testing.T) {
	ctx := context.Background()
	now := t0
	if _, err := newSvc(&fakeSessions{}, fakeRecordings{}, &now).StartPreview(ctx, acc, title); !errors.Is(err, app.ErrNoRecording) {
		t.Fatalf("no recording: %v", err)
	}
	busy := &fakeSessions{}
	addSessions(busy, 30, t0.Add(-59*time.Minute))
	if _, err := newSvc(busy, fakeRecordings{playing: rec}, &now).StartPreview(ctx, acc, title); !errors.Is(err, app.ErrLimit) {
		t.Fatalf("31st in an hour: %v", err)
	}
	old := &fakeSessions{}
	addSessions(old, 30, t0.Add(-61*time.Minute))
	ss := old
	g, err := newSvc(ss, fakeRecordings{playing: rec}, &now).StartPreview(ctx, acc, title)
	if err != nil {
		t.Fatalf("30 older than an hour: %v", err)
	}
	got := ss.all[len(ss.all)-1]
	want := domain.Session{ID: g.SID, Kind: domain.KindPreview, AccountID: acc, TitleID: title, AssetID: rec, StreamDir: "stream", CreatedAt: t0}
	if got != want || !domain.ValidSessionID(g.SID) || g.AssetID != rec || g.Stream.Base != "/stream/120000/"+g.SID+"/"+rec+"/stream/" {
		t.Fatalf("session %+v, grant %+v", got, g)
	}
}

func TestRenew(t *testing.T) {
	ctx := context.Background()
	now := t0
	ss := &fakeSessions{}
	addSessions(ss, 1, t0)
	sid := ss.all[0].ID
	ss.all = append(ss.all, domain.Session{ID: domain.NewSessionID(), Kind: domain.KindViewer, AccountID: acc, TitleID: title, AssetID: rec, StreamDir: "stream", CreatedAt: t0})
	viewerSID := ss.all[1].ID
	svc := newSvc(ss, fakeRecordings{state: "ready"}, &now)
	for name, c := range map[string]struct{ acc, sid string }{
		"other account": {other, sid},
		"viewer kind":   {acc, viewerSID},
		"unknown sid":   {acc, domain.NewSessionID()},
	} {
		if _, err := svc.Renew(ctx, c.acc, domain.KindPreview, c.sid); !errors.Is(err, app.ErrForbidden) {
			t.Errorf("%s: %v, want ErrForbidden", name, err)
		}
	}
	now = t0.Add(5 * time.Minute)
	g, err := svc.Renew(ctx, acc, domain.KindPreview, sid)
	if err != nil || g.SID != sid || g.AssetID != rec || g.Stream.Base != "/stream/120500/"+sid+"/"+rec+"/stream/" {
		t.Fatalf("Renew = %+v, %v", g, err)
	}
	if _, err := newSvc(ss, fakeRecordings{state: "superseded"}, &now).Renew(ctx, acc, domain.KindPreview, sid); !errors.Is(err, app.ErrGone) {
		t.Fatalf("superseded: %v", err)
	}
	now = t0.Add(domain.SessionMaxAge + time.Second)
	if _, err := svc.Renew(ctx, acc, domain.KindPreview, sid); !errors.Is(err, app.ErrGone) {
		t.Fatalf("12h 1s old: %v", err)
	}
	if n := len(ss.all); n != 2 {
		t.Fatalf("renew created sessions: %d", n)
	}
}
