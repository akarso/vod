package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	mediapg "github.com/akarso/vod/internal/media/adapters/postgres"
	mediaapp "github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/db/testdb"
	playbackpg "github.com/akarso/vod/internal/playback/adapters/postgres"
)

// Renewal (playback) and the sweep (media) read the same dates with two
// queries. Between them nothing a session can still be given is deleted:
// past grace a renewal is refused, and the files stay until grace + ttl +
// 1 min, so the last link signed lasts out its ttl.
func TestGrace_RenewalEndsBeforeSweepDeletes(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const grace, ttl = 6 * time.Hour, 10 * time.Minute
	addAsset := func(state string) string { // one title each: a title has one ready recording
		title := uuid.NewString()
		exec(`INSERT INTO titles (id, slug) VALUES ($1, $2)`, title, "t-"+title[:8])
		id := uuid.NewString()
		exec(`INSERT INTO assets (id, title_id, state, original_key, original_name, size_bytes, upload_id)
			VALUES ($1, $2, $3, $4, 'a.mov', 1, $5)`, id, title, state, "originals/"+id, id)
		return id
	}
	renew := playbackpg.NewRecordings(pool)
	sweep := mediapg.NewRepo(pool, nil, time.Now)
	for _, c := range []struct {
		name        string
		ago         time.Duration
		renews, del bool
	}{
		{"within grace", grace - 5*time.Minute, true, false},
		{"past grace, link still valid", grace + 5*time.Minute, false, false},
		{"past grace + ttl + 1 min", grace + ttl + 2*time.Minute, false, true},
	} {
		at := fmt.Sprintf("%d microseconds", c.ago.Microseconds())
		replaced := addAsset("superseded") // its directory is still "current"
		exec(`UPDATE assets SET superseded_at = clock_timestamp() - $2::interval WHERE id = $1`, replaced, at)
		exec(`INSERT INTO asset_stream_dirs (asset_id, dir, state) VALUES ($1, 'stream-1', 'current')`, replaced)
		repacked := addAsset("ready") // its stream-1 retired by a repack
		exec(`INSERT INTO asset_stream_dirs (asset_id, dir, state, retired_at) VALUES
			($1, 'stream-1', 'retired', clock_timestamp() - $2::interval), ($1, 'stream-2', 'current', NULL)`, repacked, at)

		info, err := sweep.SweepInfo(ctx, []string{replaced, repacked}, mediaapp.DeleteAfter(grace, ttl), mediaapp.OrphanAge)
		if err != nil {
			t.Fatal(err)
		}
		for name, got := range map[string]bool{"replaced": info[replaced].Expired, "repacked": info[repacked].Dirs["stream-1"].Expired} {
			if got != c.del {
				t.Errorf("%s, %s: sweep deletes %v, want %v", c.name, name, got, c.del)
			}
		}
		for name, id := range map[string]string{"replaced": replaced, "repacked": repacked} {
			acc, err := renew.SessionStream(ctx, id, "stream-1", grace)
			if err != nil {
				t.Fatal(err)
			}
			if ok := acc.AssetOK && acc.DirOK; ok != c.renews {
				t.Errorf("%s, %s: renews %v (%+v), want %v", c.name, name, ok, acc, c.renews)
			}
		}
	}
}

// After a restart the sweep waits until every link the previous serve
// signed has expired: at least the longest stream_ttl config accepts, plus
// the minute for clock skew that DeleteAfter also allows.
func TestRestartHold_OutlastsLongestTTL(t *testing.T) {
	if mediaapp.RestartHold < config.MaxStreamTTL+time.Minute {
		t.Fatalf("RestartHold %v < MaxStreamTTL %v + 1 min", mediaapp.RestartHold, config.MaxStreamTTL)
	}
}
