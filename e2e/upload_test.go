//go:build e2e

package e2e

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// An editor uploads a recording for a title; it arrives in chunks and the
// form then names it.
func TestAdminUploadsRecording(t *testing.T) {
	storage := t.TempDir()
	// no reserve: the test machine's temp disk may have less than the default 20 GB free
	a := startWith(t, []string{"VOD_STORAGE_DIR=" + storage, "VOD_UPLOAD_CHUNK_MB=1", "VOD_UPLOAD_RESERVE_GB=0"})
	ctx := browser(t)
	signInAdmin(t, a, ctx, "editor@example.pl", 1)

	film := make([]byte, 3<<20)
	if _, err := rand.Read(film); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "nagranie.mp4")
	if err := os.WriteFile(src, film, 0o644); err != nil {
		t.Fatal(err)
	}

	var href string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(a.base+"/admin/titles"),
		chromedp.WaitVisible(`a[href="/admin/titles/new"]`),
		chromedp.Evaluate(`[...document.querySelectorAll('main a')].find(l => l.textContent.includes('Wesele')).getAttribute('href')`, &href),
	); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(a.base+href),
		chromedp.WaitVisible(`#recording`),
	); err != nil {
		t.Fatal(err)
	}
	axe(t, ctx, "admin recording section")

	var section string
	if err := chromedp.Run(ctx,
		chromedp.SetUploadFiles(`#recording`, []string{src}, chromedp.ByQuery),
		chromedp.Click(`.upload .actions button:first-child`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	// the page reloads after the last chunk; the section then names the recording
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`section[aria-labelledby="rec-h"] strong`, chromedp.ByQuery),
		chromedp.Text(`section[aria-labelledby="rec-h"]`, &section, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(section, "nagranie.mp4") || !strings.Contains(section, "3 MB") {
		t.Fatalf("recording section after upload: %q", section)
	}
	axe(t, ctx, "admin recording uploaded")

	var originals []os.DirEntry
	for i := 0; i < 50; i++ {
		originals, _ = os.ReadDir(filepath.Join(storage, "originals"))
		if len(originals) == 1 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(originals) != 1 || !strings.HasSuffix(originals[0].Name(), ".mp4") {
		t.Fatalf("originals/ = %v", originals)
	}
	got, err := os.ReadFile(filepath.Join(storage, "originals", originals[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(film) || string(got) != string(film) {
		t.Fatalf("original is %d bytes, want the %d sent", len(got), len(film))
	}
	if left, _ := os.ReadDir(filepath.Join(storage, "uploads")); len(left) != 0 {
		t.Fatalf("uploads/ not empty: %v", left)
	}
}
