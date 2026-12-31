package app_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/akarso/vod/internal/playback/app"
	"github.com/akarso/vod/internal/playback/domain"
)

type fakeTitles struct{ published bool }

func (f fakeTitles) Published(context.Context, string) (bool, error) { return f.published, nil }

// fakeAccess: may is MayWatch's answer, can CanWatch's; calls records the order.
type fakeAccess struct {
	may, can bool
	calls    []string
}

func (f *fakeAccess) MayWatch(context.Context, string, string) (bool, error) {
	f.calls = append(f.calls, "may")
	return f.may, nil
}

func (f *fakeAccess) GrantFree(context.Context, string, string) error {
	f.calls = append(f.calls, "grant")
	return nil
}

func (f *fakeAccess) CanWatch(context.Context, string, string) (bool, error) {
	f.calls = append(f.calls, "can")
	return f.can, nil
}

var playing = fakeRecordings{playing: rec, dir: "stream", access: currentStream}

func viewerSvc(ss *fakeSessions, r fakeRecordings, published bool, a *fakeAccess) *app.Service {
	now := t0
	return newSvc(ss, r, &now).WithViewers(fakeTitles{published}, a)
}

func TestWatchGate_Reasons(t *testing.T) {
	for name, c := range map[string]struct {
		published bool
		r         fakeRecordings
		may       bool
		want      app.Reason
	}{
		"draft":        {false, playing, true, app.ReasonNotFound},
		"no recording": {true, fakeRecordings{}, true, app.ReasonNoRecording},
		"no access":    {true, playing, false, app.ReasonNoAccess},
		"ok":           {true, playing, true, app.ReasonOK},
	} {
		got, err := viewerSvc(&fakeSessions{}, c.r, c.published, &fakeAccess{may: c.may}).WatchGate(context.Background(), acc, title)
		if err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, c.want)
		}
	}
}

func TestStartViewer_GrantsThenChecks(t *testing.T) {
	ss := &fakeSessions{}
	a := &fakeAccess{may: true, can: true}
	g, err := viewerSvc(ss, playing, true, a).StartViewer(context.Background(), acc, title)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.calls, []string{"may", "grant", "can"}) {
		t.Fatalf("calls %v", a.calls)
	}
	want := domain.Session{ID: g.SID, Kind: domain.KindViewer, AccountID: acc, TitleID: title, AssetID: rec, StreamDir: "stream", CreatedAt: t0}
	if len(ss.all) != 1 || ss.all[0] != want || g.AssetID != rec {
		t.Fatalf("sessions %+v, grant %+v", ss.all, g)
	}
}

// Over the limit, a start is refused before the gate: no reads of the
// catalog or of rights, no grant.
func TestStartViewer_LimitBeforeGate(t *testing.T) {
	busy := &fakeSessions{}
	addSessions(busy, 30, t0.Add(-time.Minute))
	a := &fakeAccess{may: true, can: true}
	if _, err := viewerSvc(busy, playing, true, a).StartViewer(context.Background(), acc, title); !errors.Is(err, app.ErrLimit) || len(a.calls) != 0 {
		t.Fatalf("%v, access calls %v", err, a.calls)
	}
}

func TestStartViewer_Errors(t *testing.T) {
	busy := &fakeSessions{}
	addSessions(busy, 30, t0.Add(-time.Minute))
	for name, c := range map[string]struct {
		ss        *fakeSessions
		published bool
		r         fakeRecordings
		may, can  bool
		want      error
	}{
		"draft":          {&fakeSessions{}, false, playing, true, true, app.ErrNotFound},
		"no recording":   {&fakeSessions{}, true, fakeRecordings{}, true, true, app.ErrNoRecording},
		"no access":      {&fakeSessions{}, true, playing, false, false, app.ErrForbidden},
		"switched off":   {&fakeSessions{}, true, playing, true, false, app.ErrForbidden},
		"over the limit": {busy, true, playing, true, true, app.ErrLimit},
	} {
		_, err := viewerSvc(c.ss, c.r, c.published, &fakeAccess{may: c.may, can: c.can}).StartViewer(context.Background(), acc, title)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

func TestRenew_ViewerChecksAccess(t *testing.T) {
	ctx := context.Background()
	ss := &fakeSessions{}
	ss.all = append(ss.all, domain.Session{ID: domain.NewSessionID(), Kind: domain.KindViewer, AccountID: acc, TitleID: title, AssetID: rec, StreamDir: "stream", CreatedAt: t0})
	sid := ss.all[0].ID
	if _, err := viewerSvc(ss, playing, true, &fakeAccess{can: false}).Renew(ctx, acc, domain.KindViewer, sid); !errors.Is(err, app.ErrForbidden) {
		t.Fatalf("no right: %v", err)
	}
	if _, err := viewerSvc(ss, playing, false, &fakeAccess{can: true}).Renew(ctx, acc, domain.KindViewer, sid); !errors.Is(err, app.ErrForbidden) {
		t.Fatalf("unpublished: %v", err)
	}
	// Replaced recording within the grace period: the old one is signed.
	newer := fakeRecordings{playing: "dddddddd-0000-0000-0000-000000000001", dir: "stream-1", access: currentStream}
	g, err := viewerSvc(ss, newer, true, &fakeAccess{can: true}).Renew(ctx, acc, domain.KindViewer, sid)
	if err != nil || g.AssetID != rec {
		t.Fatalf("grace: %+v, %v", g, err)
	}
}

func TestViewer_WithoutWithViewersForbidden(t *testing.T) {
	ctx := context.Background()
	now := t0
	ss := &fakeSessions{}
	ss.all = append(ss.all, domain.Session{ID: domain.NewSessionID(), Kind: domain.KindViewer, AccountID: acc, TitleID: title, AssetID: rec, StreamDir: "stream", CreatedAt: t0})
	svc := newSvc(ss, playing, &now)
	if _, err := svc.WatchGate(ctx, acc, title); !errors.Is(err, app.ErrForbidden) {
		t.Fatalf("WatchGate: %v", err)
	}
	if _, err := svc.StartViewer(ctx, acc, title); !errors.Is(err, app.ErrForbidden) {
		t.Fatalf("StartViewer: %v", err)
	}
	if _, err := svc.Renew(ctx, acc, domain.KindViewer, ss.all[0].ID); !errors.Is(err, app.ErrForbidden) {
		t.Fatalf("Renew: %v", err)
	}
	if len(ss.all) != 1 {
		t.Fatal("a session was stored")
	}
}
