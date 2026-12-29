//go:build e2e

package e2e

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// A staging server on plain HTTP under a host name (not localhost): browsers send
// Sec-Fetch-Site only to HTTPS and localhost, so the same-origin check of the verify
// form rests on its Origin header. Signing in must work there too.
func TestSignInOverPlainHTTPOnAHostName(t *testing.T) {
	a := startWith(t, []string{"VOD_VIEWER_ACCOUNTS=true"})
	create := exec.Command(a.bin, "admin:create", "boss@example.pl")
	create.Env = a.env
	if out, err := create.CombinedOutput(); err != nil {
		t.Fatalf("admin:create: %v\n%s", err, out)
	}
	// vod.test resolves to the app; the request's Host is then vod.test:<port>
	host := strings.Replace(a.base, "127.0.0.1", "vod.test", 1)
	for i, tc := range []struct{ name, login, email, button, done string }{
		{"admin", "/admin/login", "boss@example.pl", "button.primary", ".logout"},
		{"viewer", "/en/account/login", "viewer@example.pl", "button.button", "main strong"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := browserWith(t, chromedp.Flag("host-resolver-rules", "MAP vod.test 127.0.0.1"))
			if err := chromedp.Run(ctx,
				chromedp.Navigate(host+tc.login),
				chromedp.WaitVisible("#email"),
				chromedp.SendKeys("#email", tc.email),
				chromedp.Click(`button[type=submit]`),
				chromedp.WaitVisible(`[role=status]`),
			); err != nil {
				t.Fatal(err)
			}
			link := strings.Replace(waitLink(t, a, i+1), a.base, host, 1)
			var body string
			if err := chromedp.Run(ctx,
				chromedp.Navigate(link),
				chromedp.WaitVisible(tc.button),
				chromedp.Click(tc.button),
				chromedp.Sleep(time.Second), // the form's POST navigates
				chromedp.WaitReady("body"),
				chromedp.Poll(`!!document.querySelector('`+tc.done+`') || document.body.innerText.includes('refused')`, nil,
					chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Evaluate(`document.body.innerText`, &body),
			); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(body, "refused") {
				t.Fatalf("confirming the link over plain HTTP was refused: %q", body)
			}
		})
	}
}

// browserWith is browser with extra Chrome flags.
func browserWith(t *testing.T, extra ...chromedp.ExecAllocatorOption) context.Context {
	t.Helper()
	opts := append(append(chromedp.DefaultExecAllocatorOptions[:], chromedp.Flag("no-sandbox", true), chromedp.Flag("disable-gpu", true)), extra...)
	actx, cancelA := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancelC := chromedp.NewContext(actx)
	ctx, cancelT := context.WithTimeout(ctx, 60*time.Second)
	t.Cleanup(func() { cancelT(); cancelC(); cancelA() })
	return ctx
}
