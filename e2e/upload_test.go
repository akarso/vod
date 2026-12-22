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

	// an upload left unfinished in this browser (tus-js-client keeps it in localStorage)
	// is named after a reload, before any file is picked
	titleID := strings.TrimPrefix(href, "/admin/titles/")
	var note string
	var staleKept bool
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`localStorage.setItem('tus::tus-br-spektakl.mov-video/quicktime-1000-1::1', JSON.stringify({
			size: 1000, metadata: {title_id: '`+titleID+`', filename: 'spektakl.mov'}, creationTime: new Date().toString(),
			uploadUrl: '/admin/uploads/abc'}));
		localStorage.setItem('tus::tus-br-stary.mov-video/quicktime-9-1::1', JSON.stringify({
			size: 9, metadata: {title_id: '`+titleID+`', filename: 'stary.mov'}, creationTime: new Date(Date.now() - 8*864e5).toString(),
			uploadUrl: '/admin/uploads/old'}))`, nil),
		chromedp.Reload(),
		chromedp.WaitVisible(`#recording`),
		chromedp.Poll(`document.querySelector('.upload-status').innerText.includes('spektakl.mov')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Text(`.upload-status`, &note, chromedp.ByQuery),
		chromedp.Evaluate(`localStorage.getItem('tus::tus-br-stary.mov-video/quicktime-9-1::1') !== null`, &staleKept),
		chromedp.Evaluate(`localStorage.clear()`, nil),
	); err != nil {
		t.Fatalf("unfinished upload not named after reload: %v (status %q)", err, note)
	}
	// created more than 7 days ago: not announced, but kept. The server sweeps by the last
	// chunk, not by creation, so the upload may still be alive; tus-js-client drops the
	// record itself once the server answers 404.
	if strings.Contains(note, "stary.mov") || !staleKept {
		t.Fatalf("old upload: status %q, record kept %v; want not announced and kept", note, staleKept)
	}

	// a file picked by mistake and then replaced: the second one is what gets sent
	decoy := filepath.Join(t.TempDir(), "zwiastun.mp4")
	if err := os.WriteFile(decoy, []byte("wrong file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx,
		chromedp.SetUploadFiles(`#recording`, []string{decoy}, chromedp.ByQuery),
		chromedp.WaitVisible(`.upload .actions button:first-child`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}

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
