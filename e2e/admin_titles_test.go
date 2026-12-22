//go:build e2e

package e2e

import (
	"image/color"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// An editor creates a title, adds a picture and publishes it; viewers then see it.
func TestAdminManagesTitle(t *testing.T) {
	a := start(t)
	ctx := browser(t)
	chromedp.ListenTarget(ctx, func(ev any) { // accept the "Publish?" confirmation
		if _, ok := ev.(*page.EventJavascriptDialogOpening); ok {
			go func() { _ = chromedp.Run(ctx, page.HandleJavaScriptDialog(true)) }()
		}
	})
	signInAdmin(t, a, ctx, "editor@example.pl", 1)

	if err := chromedp.Run(ctx,
		chromedp.Click(`nav a[href="/admin/titles"]`),
		chromedp.WaitVisible(`a[href="/admin/titles/new"]`),
	); err != nil {
		t.Fatal(err)
	}
	axe(t, ctx, "admin titles list")

	var slug string
	if err := chromedp.Run(ctx,
		chromedp.Click(`a[href="/admin/titles/new"]`),
		chromedp.WaitVisible(`#name-pl`),
	); err != nil {
		t.Fatal(err)
	}
	axe(t, ctx, "admin new title")
	// a wrong year first: the error is next to the field and the typed name stays
	if err := chromedp.Run(ctx,
		chromedp.SendKeys(`#name-pl`, "Ogród o zmierzchu"),
		chromedp.SendKeys(`#year`, "1800"),
		chromedp.Click(`form.form button.primary`),
		chromedp.WaitVisible(`#year-error`),
	); err != nil {
		t.Fatal(err)
	}
	axe(t, ctx, "admin title form with errors")
	if err := chromedp.Run(ctx,
		chromedp.SetValue(`#year`, "2023"),
		chromedp.Click(`form.form button.primary`),
		chromedp.WaitVisible(`[role=status]`),
		chromedp.Value(`#slug`, &slug),
	); err != nil {
		t.Fatal(err)
	}
	if slug != "ogrod-o-zmierzchu" {
		t.Fatalf("slug = %q", slug)
	}
	axe(t, ctx, "admin title saved")

	img := filepath.Join(t.TempDir(), "plakat.png")
	writePNG(t, img, color.RGBA{40, 90, 120, 255})
	var thumbOK bool
	if err := chromedp.Run(ctx,
		chromedp.SetUploadFiles(`#image`, []string{img}, chromedp.ByQuery),
		chromedp.Click(`form[enctype] button[type=submit]`),
		chromedp.WaitVisible(`.images img`),
		// thumbnails load lazily and sit below the recording section: scroll to them first
		chromedp.ScrollIntoView(`.images img`),
		chromedp.Poll(`(() => { const i = document.querySelector('.images img'); return i.complete && i.naturalWidth > 0 })()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate(`(() => { const i = document.querySelector('.images img'); return i.complete && i.naturalWidth > 0 })()`, &thumbOK),
	); err != nil {
		t.Fatal(err)
	}
	if !thumbOK {
		t.Fatal("thumbnail did not load")
	}

	var status string
	if err := chromedp.Run(ctx,
		chromedp.Click(`form[action$="/publish"] button`),
		chromedp.WaitVisible(`a[href="/catalog/ogrod-o-zmierzchu"]`),
		chromedp.Text(`[role=status]`, &status),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, "opublikowany") {
		t.Fatalf("status after publish = %q", status)
	}
	axe(t, ctx, "admin title published")

	var h1 string
	var imgOK bool
	if err := chromedp.Run(ctx,
		chromedp.Click(`a[href="/catalog/ogrod-o-zmierzchu"]`),
		chromedp.WaitVisible(`.title-page h1`),
		chromedp.Text(`.title-page h1`, &h1),
		chromedp.Evaluate(`(() => { const i = document.querySelector('.gallery img'); return !!i && i.complete && i.naturalWidth > 0 && i.src.includes('/media/titles/ogrod-o-zmierzchu/') })()`, &imgOK),
	); err != nil {
		t.Fatal(err)
	}
	if h1 != "Ogród o zmierzchu" || !imgOK {
		t.Fatalf("public page h1=%q image=%v", h1, imgOK)
	}
}
