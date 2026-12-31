//go:build e2e

package e2e

import (
	"context"
	"io"
	"mime/quotedprintable"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

var linkRe = regexp.MustCompile(`https?://[^\s"<>]+/login/verify\?token=[A-Za-z0-9_-]+`)

// waitLink waits for the sign-in mail and returns its link (decoded from quoted-printable).
func waitLink(t *testing.T, a app, n int) string {
	t.Helper()
	for i := 0; i < 100; i++ {
		if m := a.smtp.Mail(); len(m) >= n {
			// The link is in the quoted-printable plain and html parts; decoding the whole body is enough to find it.
			dec, err := decodeQP(m[n-1].Data)
			if err != nil {
				t.Fatal(err)
			}
			if l := linkRe.FindString(dec); l != "" {
				return l
			}
			t.Fatalf("no link in mail:\n%s", dec)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("no mail arrived")
	return ""
}

func decodeQP(data string) (string, error) {
	b, err := readAll(quotedprintable.NewReader(strings.NewReader(data)))
	return string(b), err
}

// signInAdmin creates an admin and signs the browser in through the e-mailed link
// (mail number n in the test relay).
func signInAdmin(t *testing.T, a app, ctx context.Context, email string, n int) {
	t.Helper()
	create := exec.Command(a.bin, "admin:create", email)
	create.Env = a.env
	if out, err := create.CombinedOutput(); err != nil {
		t.Fatalf("admin:create: %v\n%s", err, out)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(a.base+"/admin/login"),
		chromedp.WaitVisible("#email"),
		chromedp.SendKeys("#email", email),
		chromedp.Click(`button[type=submit]`),
		chromedp.WaitVisible(`[role=status]`),
	); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(waitLink(t, a, n)),
		chromedp.WaitVisible(`button.primary`),
		chromedp.Click(`button.primary`),
		chromedp.WaitVisible(`.logout`),
	); err != nil {
		t.Fatal(err)
	}
}

func TestAdminSignsInWithEmailedLink(t *testing.T) {
	a := start(t)
	create := exec.Command(a.bin, "admin:create", "boss@example.pl")
	create.Env = a.env
	if out, err := create.CombinedOutput(); err != nil {
		t.Fatalf("admin:create: %v\n%s", err, out)
	}
	ctx := browser(t)

	var heading string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(a.base+"/admin/login"),
		chromedp.WaitVisible("#email"),
		chromedp.Text("h1", &heading),
	); err != nil {
		t.Fatal(err)
	}
	axe(t, ctx, "admin login form")

	if err := chromedp.Run(ctx,
		chromedp.SendKeys("#email", "boss@example.pl"),
		chromedp.Click(`button[type=submit]`),
		chromedp.WaitVisible(`[role=status]`),
	); err != nil {
		t.Fatal(err)
	}
	axe(t, ctx, "admin login sent")

	link := waitLink(t, a, 1)
	var panel string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(link),
		chromedp.WaitVisible(`button.primary`),
	); err != nil {
		t.Fatal(err)
	}
	axe(t, ctx, "admin verify")
	if err := chromedp.Run(ctx,
		chromedp.Click(`button.primary`),
		chromedp.WaitVisible(`.logout`),
		chromedp.Text("h1", &panel),
	); err != nil {
		t.Fatal(err)
	}
	if panel != "Pulpit" {
		t.Fatalf("dashboard h1 = %q", panel)
	}
	axe(t, ctx, "admin dashboard")

	// the used link is dead
	var again string
	if err := chromedp.Run(ctx,
		chromedp.Click(`.logout button`),
		chromedp.WaitVisible("#email"),
		chromedp.Navigate(link),
		chromedp.WaitVisible(`button.primary`),
		chromedp.Click(`button.primary`),
		chromedp.WaitVisible(`[role=alert]`),
		chromedp.Text(`[role=alert]`, &again),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(again, "nieprawidłowy") {
		t.Fatalf("reused link message = %q", again)
	}
}

func TestViewerAccountsHiddenByDefault(t *testing.T) {
	a := start(t)
	ctx := browser(t)
	var status int64
	var hasLink bool
	if err := chromedp.Run(ctx,
		chromedp.Navigate(a.base+"/"),
		chromedp.WaitVisible("h1"),
		chromedp.Evaluate(`!!document.querySelector('a[href="/account"]')`, &hasLink),
		chromedp.Navigate(a.base+"/account/login"),
		chromedp.WaitVisible("h1"),
		chromedp.Evaluate(`performance.getEntriesByType("navigation")[0].responseStatus`, &status),
	); err != nil {
		t.Fatal(err)
	}
	if hasLink || status != 404 {
		t.Fatalf("account link=%v status=%d; viewer accounts must be hidden", hasLink, status)
	}
}

func TestViewerSignsInWhenEnabled(t *testing.T) {
	a := startWith(t, []string{"VOD_VIEWER_ACCOUNTS=true"})
	ctx := browser(t)
	var who string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(a.base+"/en/account/login"),
		chromedp.WaitVisible("#email"),
	); err != nil {
		t.Fatal(err)
	}
	axe(t, ctx, "viewer login form")
	if err := chromedp.Run(ctx,
		chromedp.SendKeys("#email", "viewer@example.pl"),
		chromedp.Click(`button[type=submit]`),
		chromedp.WaitVisible(`[role=status]`),
	); err != nil {
		t.Fatal(err)
	}
	link := waitLink(t, a, 1)
	if !strings.Contains(link, "/en/account/login/verify") {
		t.Fatalf("link must keep the language: %s", link)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(link),
		chromedp.WaitVisible(`button.button`),
		chromedp.Click(`button.button`),
		chromedp.WaitVisible(`.site-header`),
		chromedp.Text(`main strong`, &who),
	); err != nil {
		t.Fatal(err)
	}
	if who != "viewer@example.pl" {
		t.Fatalf("account shows %q", who)
	}
	axe(t, ctx, "viewer account")
}

// A viewer sent to sign in from a player page comes back to it, even when
// the e-mailed link is opened in another browser (the address travels with
// the link, not with the cookie). Polonia's form carries next.
func TestViewerSignsInAndReturns(t *testing.T) {
	dir, err := filepath.Abs("../themes/polonia")
	if err != nil {
		t.Fatal(err)
	}
	a := startWith(t, []string{"VOD_VIEWER_ACCOUNTS=true", "VOD_THEME_DIR=" + dir, "VOD_SITE_NAME=Teatr Polonia"})
	if err := chromedp.Run(browser(t),
		chromedp.Navigate(a.base+"/account/login?next=/catalog/wesele/watch"),
		chromedp.WaitVisible("#email"),
		chromedp.SendKeys("#email", "viewer@example.pl"),
		chromedp.Click(`button[type=submit]`),
		chromedp.WaitVisible(`[role=status]`),
	); err != nil {
		t.Fatal(err)
	}
	link := waitLink(t, a, 1)
	ctx := browser(t)
	if err := chromedp.Run(ctx,
		chromedp.Navigate(link),
		chromedp.WaitVisible(`button.button`),
		chromedp.Click(`button.button`),
	); err != nil {
		t.Fatal(err)
	}
	var at string
	for i := 0; i < 100; i++ { // the confirm page is left by a redirect
		if err := chromedp.Run(ctx, chromedp.Location(&at)); err == nil && !strings.Contains(at, "/account/login") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The player page comes in S5 PR 3c: the address is checked, not the page.
	if at != a.base+"/catalog/wesele/watch" {
		t.Fatalf("after sign-in at %q", at)
	}
}

func readAll(r io.Reader) ([]byte, error) { return io.ReadAll(r) }
