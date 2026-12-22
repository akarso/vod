//go:build e2e

package e2e

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/google/uuid"
)

// An editor watches a recording being processed: the percentage is shown,
// and when processing ends the section switches to the result by itself.
func TestAdminRecordingStatusRefreshes(t *testing.T) {
	a := startWith(t, []string{"VOD_STORAGE_DIR=" + t.TempDir(), "VOD_UPLOAD_RESERVE_GB=0"})
	ctx := browser(t)
	signInAdmin(t, a, ctx, "editor@example.pl", 1)

	var href string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(a.base+"/admin/titles"),
		chromedp.WaitVisible(`a[href="/admin/titles/new"]`),
		chromedp.Evaluate(`[...document.querySelectorAll('main a')].find(l => l.textContent.includes('Wesele')).getAttribute('href')`, &href),
	); err != nil {
		t.Fatal(err)
	}
	titleID := strings.TrimPrefix(href, "/admin/titles/")
	assetID, jobID := uuid.NewString(), uuid.NewString()
	db := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := a.db.Exec(db, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO assets (id, title_id, state, original_key, original_name, size_bytes, upload_id, created_at)
		VALUES ($1, $2, 'uploaded', 'originals/u1.mov', 'Wesele.MOV', 5368709120, 'u1', now())`, assetID, titleID)
	exec(`INSERT INTO encoding_jobs (id, asset_id, state, progress, eta_seconds, lease_owner, lease_token, lease_until, started_at)
		VALUES ($1, $2, 'running', 0.42, 4200, 'enc', gen_random_uuid(), now() + interval '1 hour', now())`, jobID, assetID)
	exec(`INSERT INTO encoder_instances (owner, seen_at) VALUES ('enc', now())`)

	var text string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(a.base+href),
		chromedp.WaitVisible(`.rec-status progress`),
		chromedp.Text(`.rec-status`, &text, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "42%") || !strings.Contains(text, "1 h 10 min") {
		t.Fatalf("running status = %q", text)
	}
	axe(t, ctx, "admin recording processing")

	// the poll updates the percentage in place
	exec(`UPDATE encoding_jobs SET progress = 0.57, eta_seconds = 600 WHERE id = $1`, jobID)
	if err := chromedp.Run(ctx,
		chromedp.Poll(`document.querySelector('.rec-status').innerText.includes('57%')`, nil, chromedp.WithPollingTimeout(8*time.Second)),
	); err != nil {
		t.Fatalf("percentage not updated: %v", err)
	}

	// the encoder dies: its lease runs out and nobody requeues the job;
	// the open page warns by itself, and stops warning when it is back
	exec(`UPDATE encoding_jobs SET lease_until = now() - interval '2 minutes' WHERE id = $1`, jobID)
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`.rec-status p.error`), // the page reloads: wait for the element, not a poll
		chromedp.Text(`.rec-status p.error`, &text, chromedp.ByQuery),
	); err != nil || !strings.Contains(text, "Encoder nie odpowiada") {
		t.Fatalf("no encoder-down warning on a running job: %q, %v", text, err)
	}
	axe(t, ctx, "admin recording encoder down")
	exec(`UPDATE encoding_jobs SET lease_until = now() + interval '1 hour' WHERE id = $1`, jobID)
	if err := chromedp.Run(ctx, chromedp.WaitNotPresent(`.rec-status p.error`)); err != nil {
		t.Fatalf("warning kept after the encoder came back: %v", err)
	}

	exec(`UPDATE encoding_jobs SET state = 'succeeded', progress = 1, finished_at = now(), lease_owner = NULL, lease_token = NULL, lease_until = NULL WHERE id = $1`, jobID)
	exec(`UPDATE assets SET state = 'ready', duration_ms = 7293000, width = 1920, height = 800, has_audio = true WHERE id = $1`, assetID)
	exec(`INSERT INTO asset_renditions (asset_id, name, width, height, bitrate_kbps) VALUES ($1, '1080', 1920, 800, 5000), ($1, '720', 1280, 534, 2800)`, assetID)
	if err := chromedp.Run(ctx,
		// the page reloads itself when the state changes
		chromedp.WaitVisible(`img.rec-thumb`),
		chromedp.Text(`.rec-status`, &text, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("section did not switch to the result: %v", err)
	}
	if !strings.Contains(text, "Gotowe do odtwarzania: 2:01:33") || !strings.Contains(text, "1080p, 720p") {
		t.Fatalf("ready status = %q", text)
	}
	axe(t, ctx, "admin recording processed")
}
