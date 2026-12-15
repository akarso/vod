package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestClientIP(t *testing.T) {
	w := &Web{Deps{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8")}}}
	cases := []struct{ remote, realIP, want string }{
		{"203.0.113.9:1234", "", "203.0.113.9"},
		{"203.0.113.9:1234", "6.6.6.6", "203.0.113.9"},    // untrusted peer: header is forged, ignored
		{"10.0.0.5:80", "198.51.100.7", "198.51.100.7"},   // trusted proxy: header believed
		{"192.168.1.5:80", "198.51.100.7", "192.168.1.5"}, // private but not listed: not trusted
		{"127.0.0.1:80", "not-an-ip", "127.0.0.1"},
		{"[::ffff:203.0.113.9]:80", "", "203.0.113.9"}, // v4-mapped = same bucket as plain v4
		{"127.0.0.1:80", "::ffff:198.51.100.7", "198.51.100.7"},
		{"[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:80", "", "2001:db8:1:2::/64"},
		{"[2001:db8:1:2:1111:2222:3333:4444]:80", "", "2001:db8:1:2::/64"}, // same /64, same bucket
		{"[fe80::1%eth0]:80", "", "fe80::/64"},                             // zone stripped
		{"garbage", "", "unknown"},
		{"also-garbage", "", "unknown"}, // every unparsable peer shares one bucket
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.realIP != "" {
			r.Header.Set("X-Real-IP", c.realIP)
		}
		if got := w.clientIP(r); got != c.want {
			t.Errorf("%s real=%q -> %q, want %q", c.remote, c.realIP, got, c.want)
		}
	}
}

func TestOriginOK(t *testing.T) {
	w := &Web{Deps{BaseURL: "https://Vod.Example.pl"}}
	for origin, want := range map[string]bool{
		"https://vod.example.pl":      true,
		"HTTPS://VOD.EXAMPLE.PL":      true,
		"http://vod.example.pl":       false, // scheme differs from the public one
		"https://evil.example":        false,
		"https://vod.example.pl/path": false,
		"null":                        false,
	} {
		if got := w.originOK(origin, "internal:8080"); got != want {
			t.Errorf("%q = %v, want %v", origin, got, want)
		}
	}
	if !w.originOK("https://internal:8080", "internal:8080") {
		t.Error("origin naming the request host, with the public scheme, must pass")
	}
	if w.originOK("http://internal:8080", "internal:8080") {
		t.Error("a plain-http origin must not pass for an https site")
	}
}

func TestFailIsQuietOnlyWhenTheClientIsGone(t *testing.T) {
	var logs bytes.Buffer
	w := &Web{Deps{Log: slog.New(slog.NewTextHandler(&logs, nil))}}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	rw := httptest.NewRecorder()
	w.fail(rw, httptest.NewRequest("POST", "/admin/login", nil).WithContext(gone), "request link", fmt.Errorf("tx: %w", context.Canceled))
	if rw.Code != 503 || logs.Len() != 0 {
		t.Fatalf("client gone: status %d, logged %q; want a quiet 503", rw.Code, logs.String())
	}
	// a server-side deadline (query or pool timeout) with the client still there: a fault to see
	rw = httptest.NewRecorder()
	w.fail(rw, httptest.NewRequest("POST", "/admin/login", nil), "request link", fmt.Errorf("acquire: %w", context.DeadlineExceeded))
	if rw.Code != 503 || rw.Header().Get("Retry-After") == "" || !strings.Contains(logs.String(), "deadline") {
		t.Fatalf("server deadline: status %d, retry %q, logged %q", rw.Code, rw.Header().Get("Retry-After"), logs.String())
	}
	logs.Reset()
	rw = httptest.NewRecorder()
	w.fail(rw, httptest.NewRequest("POST", "/admin/login", nil), "request link", errors.New("boom"))
	if rw.Code != 500 || logs.Len() == 0 {
		t.Fatalf("a real failure: status %d, logged %q", rw.Code, logs.String())
	}
}
