package web

import (
	"net/http/httptest"
	"testing"
)

func TestClientIP(t *testing.T) {
	cases := []struct {
		remote, realIP, want string
	}{
		{"203.0.113.9:1234", "", "203.0.113.9"},
		{"203.0.113.9:1234", "6.6.6.6", "203.0.113.9"},  // public peer: header is forged, ignored
		{"10.0.0.5:80", "198.51.100.7", "198.51.100.7"}, // nginx in front: header trusted
		{"127.0.0.1:80", "not-an-ip", "127.0.0.1"},
		{"[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:80", "", "2001:db8:1:2::/64"},
		{"[2001:db8:1:2:1111:2222:3333:4444]:80", "", "2001:db8:1:2::/64"}, // same /64, same bucket
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.realIP != "" {
			r.Header.Set("X-Real-IP", c.realIP)
		}
		if got := clientIP(r); got != c.want {
			t.Errorf("%s real=%q -> %q, want %q", c.remote, c.realIP, got, c.want)
		}
	}
}
