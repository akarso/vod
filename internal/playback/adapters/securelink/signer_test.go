package securelink_test

import (
	"crypto/md5"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/playback/adapters/securelink"
)

var (
	secret = strings.Repeat("s", 43)
	now    = time.Unix(1_800_000_000, 0)
)

const (
	sid   = "AAAAAAAAAAAAAAAAAAAAAA"
	asset = "11111111-1111-1111-1111-111111111111"
)

// sig is what nginx computes: secure_link_md5 "$secure_link_expires$sid$asset$dir $vod_stream_secret".
func sig(text string) string {
	h := md5.Sum([]byte(text))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func TestSigner_MatchesNginxExpression(t *testing.T) {
	s, err := securelink.New(secret, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Sign(sid, asset, "stream", now)
	if err != nil {
		t.Fatal(err)
	}
	want := sig("1800000600" + sid + asset + "stream " + secret)
	if len(want) != 22 {
		t.Fatalf("sig length %d", len(want))
	}
	if u.Base != "/stream/1800000600/"+want+"/"+sid+"/"+asset+"/stream/" || u.TTL != 10*time.Minute {
		t.Fatalf("url = %+v, want sig %s", u, want)
	}
	u2, err := s.Sign(sid, asset, "stream-12", now)
	if err != nil || !strings.HasSuffix(u2.Base, "/stream-12/") || !strings.Contains(u2.Base, sig("1800000600"+sid+asset+"stream-12 "+secret)) {
		t.Fatalf("stream-12: %+v, %v", u2, err)
	}
}

func TestSigner_Refuses(t *testing.T) {
	s, err := securelink.New(secret, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ sid, asset, dir string }{
		{"short", asset, "stream"},
		{sid, "not-a-uuid", "stream"},
		{sid, asset, "stream.old-1"},
		{sid, asset, "stream-"},
		{sid, asset, "../x"},
	} {
		if _, err := s.Sign(c.sid, c.asset, c.dir, now); err == nil {
			t.Errorf("Sign(%q, %q, %q): no error", c.sid, c.asset, c.dir)
		}
	}
	for _, bad := range []string{strings.Repeat("s", 42), strings.Repeat("s", 42) + "$", strings.Repeat("s", 42) + "\""} {
		if _, err := securelink.New(bad, time.Minute); err == nil {
			t.Errorf("New(%q): no error", bad)
		}
	}
	if _, err := securelink.New(secret, 0); err == nil {
		t.Error("New with ttl 0: no error")
	}
}

func TestSigner_CheckPath(t *testing.T) {
	s, _ := securelink.New(secret, 10*time.Minute)
	p := s.CheckPath(now)
	want := "/stream/1800000600/" + sig("1800000600"+securelink.CheckSessionID+"_checkstream "+secret) + "/" + securelink.CheckSessionID + "/_check/stream/check.m3u8"
	if p != want || len(securelink.CheckSessionID) != 22 {
		t.Fatalf("CheckPath = %q, want %q", p, want)
	}
}
