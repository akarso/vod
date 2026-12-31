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

func (f *fakeSessions) CreateLimited(_ context.Context, s domain.Session, since time.Time, max int) error {
	n := 0
	for _, x := range f.all {
		if x.AccountID == s.AccountID && !x.CreatedAt.Before(since) {
			n++
		}
	}
	if n >= max {
		return app.ErrLimit
	}
	f.all = append(f.all, s)
	return nil
}

func (f *fakeSessions) CountSince(_ context.Context, account string, since time.Time) (int, error) {
	n := 0
	for _, x := range f.all {
		if x.AccountID == account && !x.CreatedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

func (f *fakeSessions) Get(_ context.Context, id string) (*domain.Session, error) {
	for _, s := range f.all {
		if s.ID == id {
			return &s, nil
		}
	}
	return nil, nil
}

// fakeRecordings: playing/dir is the title's ready recording; access is
// what SessionStream answers per stream directory, grace what it was asked.
type fakeRecordings struct {
	playing, dir string
	access       map[string]app.StreamAccess
	grace        *time.Duration
}

func (f fakeRecordings) Playing(context.Context, string) (string, string, error) {
	return f.playing, f.dir, nil
}

func (f fakeRecordings) SessionStream(_ context.Context, _, dir string, grace time.Duration) (app.StreamAccess, error) {
	if f.grace != nil {
		*f.grace = grace
	}
	return f.access[dir], nil
}

var currentStream = map[string]app.StreamAccess{"stream": {AssetOK: true, DirOK: true}}

type fakeSigner struct{}

func (fakeSigner) Sign(sid, asset, dir string, now time.Time) (app.StreamURL, error) {
	return app.StreamURL{Base: "/stream/" + now.Format("150405") + "/" + sid + "/" + asset + "/" + dir + "/", TTL: 10 * time.Minute}, nil
}

var t0 = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

func newSvc(ss *fakeSessions, r fakeRecordings, now *time.Time) *app.Service {
	return app.NewService(ss, r, fakeSigner{}, func() time.Time { return *now }, 6*time.Hour)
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
	if _, err := newSvc(busy, fakeRecordings{playing: rec, dir: "stream"}, &now).StartPreview(ctx, acc, title); !errors.Is(err, app.ErrLimit) {
		t.Fatalf("31st in an hour: %v", err)
	}
	old := &fakeSessions{}
	addSessions(old, 30, t0.Add(-61*time.Minute))
	ss := old
	g, err := newSvc(ss, fakeRecordings{playing: rec, dir: "stream"}, &now).StartPreview(ctx, acc, title)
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
	svc := newSvc(ss, fakeRecordings{access: currentStream}, &now)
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
	now = t0.Add(domain.SessionMaxAge + time.Second)
	if _, err := svc.Renew(ctx, acc, domain.KindPreview, sid); !errors.Is(err, app.ErrGone) {
		t.Fatalf("12h 1s old: %v", err)
	}
	if n := len(ss.all); n != 2 {
		t.Fatalf("renew created sessions: %d", n)
	}
}

func TestStartPreview_UsesCurrentDir(t *testing.T) {
	now := t0
	ss := &fakeSessions{}
	g, err := newSvc(ss, fakeRecordings{playing: rec, dir: "stream-3"}, &now).StartPreview(context.Background(), acc, title)
	if err != nil {
		t.Fatal(err)
	}
	if ss.all[0].StreamDir != "stream-3" || g.Stream.Base != "/stream/120000/"+g.SID+"/"+rec+"/stream-3/" {
		t.Fatalf("session dir %q, grant %q", ss.all[0].StreamDir, g.Stream.Base)
	}
}

func renewOne(t *testing.T, r fakeRecordings) (app.Grant, error) {
	t.Helper()
	now := t0.Add(time.Minute)
	ss := &fakeSessions{}
	addSessions(ss, 1, t0)
	return newSvc(ss, r, &now).Renew(context.Background(), acc, domain.KindPreview, ss.all[0].ID)
}

func TestRenew_PR1SessionStillRenews(t *testing.T) {
	// A session opened before this change names "stream"; the migration
	// backfilled it as current.
	if _, err := renewOne(t, fakeRecordings{access: currentStream}); err != nil {
		t.Fatalf("PR 1 session: %v", err)
	}
}

// A session on a replaced recording keeps its own recording and directory
// while SessionStream says both are within the grace period.
func TestRenew_AfterReplacementSignsOldAssetAndDir(t *testing.T) {
	now := t0.Add(time.Hour)
	ss := &fakeSessions{all: []domain.Session{{ID: domain.NewSessionID(), Kind: domain.KindPreview, AccountID: acc, TitleID: title, AssetID: rec, StreamDir: "stream-1", CreatedAt: t0}}}
	var grace time.Duration
	r := fakeRecordings{playing: "dddddddd-0000-0000-0000-000000000001", dir: "stream-1", grace: &grace,
		access: map[string]app.StreamAccess{"stream-1": {AssetOK: true, DirOK: true}}}
	sid := ss.all[0].ID
	g, err := newSvc(ss, r, &now).Renew(context.Background(), acc, domain.KindPreview, sid)
	if err != nil || g.AssetID != rec || g.Stream.Base != "/stream/130000/"+sid+"/"+rec+"/stream-1/" {
		t.Fatalf("Renew = %+v, %v", g, err)
	}
	if grace != 6*time.Hour {
		t.Fatalf("SessionStream asked with grace %v, want the service's 6h", grace)
	}
}

func TestRenew_PastGraceGone(t *testing.T) {
	now := t0.Add(time.Hour)
	for name, a := range map[string]app.StreamAccess{
		"recording past grace": {DirOK: true},
		"directory past grace": {AssetOK: true},
		"both":                 {},
	} {
		ss := &fakeSessions{}
		addSessions(ss, 1, t0)
		r := fakeRecordings{access: map[string]app.StreamAccess{"stream": a}}
		if _, err := newSvc(ss, r, &now).Renew(context.Background(), acc, domain.KindPreview, ss.all[0].ID); !errors.Is(err, app.ErrGone) {
			t.Errorf("%s: %v, want ErrGone", name, err)
		}
	}
}
