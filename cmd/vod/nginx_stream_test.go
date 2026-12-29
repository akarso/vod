package main

import (
	"crypto/md5"
	"encoding/base64"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/platform/testnginx"
	"github.com/akarso/vod/internal/playback/adapters/securelink"
)

const (
	streamAsset = "11111111-1111-1111-1111-111111111111"
	streamOther = "22222222-2222-2222-2222-222222222222"
	streamSID   = "AAAAAAAAAAAAAAAAAAAAAA"
	streamSID2  = "BBBBBBBBBBBBBBBBBBBBBB"
	encodedRoot = "/srv/vod/storage/encoded/"
)

func streamFiles() map[string][]byte {
	return map[string][]byte{
		encodedRoot + streamAsset + "/stream/master.m3u8":       []byte("#EXTM3U\n"),
		encodedRoot + streamAsset + "/stream/v360/1.m4s":        []byte("seg"),
		encodedRoot + streamAsset + "/stream-2/master.m3u8":     []byte("#EXTM3U\n"),
		encodedRoot + streamAsset + "/stream-2/v360/1.m4s":      []byte("seg2"),
		encodedRoot + streamAsset + "/stream/manifest.mpd":      []byte("<MPD/>"),
		encodedRoot + streamAsset + "/stream/subs/pl.vtt":       []byte("WEBVTT\n"),
		encodedRoot + streamAsset + "/stream.old-1/master.m3u8": []byte("#EXTM3U\n"),
		encodedRoot + streamAsset + "/v360.mp4":                 []byte("rung"),
		encodedRoot + "_check/stream/check.m3u8":                []byte("#EXTM3U\n"),
		"/srv/vod/storage/originals/x.mov":                      []byte("original"),
	}
}

func get(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func signed(t *testing.T, secret, sid, asset, dir string, now time.Time) string {
	t.Helper()
	s, err := securelink.New(secret, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Sign(sid, asset, dir, now)
	if err != nil {
		t.Fatal(err)
	}
	return u.Base
}

func TestNginx_StreamLinks(t *testing.T) {
	files := streamFiles()
	locked := encodedRoot + streamAsset + "/stream/v360/2.m4s"
	files[locked] = []byte("unreadable") // root's, 0600: nginx's worker cannot open it (EACCES)
	base, logs := testnginx.Start(t, testnginx.Options{Upstream: appStub(), Secret: testStreamSecret, Files: files, Modes: map[string]int64{locked: 0o600}})
	now := time.Now()
	ok := signed(t, testStreamSecret, streamSID, streamAsset, "stream", now)

	resp, _ := get(t, base+ok+"master.m3u8")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/vnd.apple.mpegurl" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("playlist: %d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
	}
	resp, body := get(t, base+ok+"v360/1.m4s")
	if resp.StatusCode != 200 || body != "seg" || resp.Header.Get("Cache-Control") != "private, max-age=600" || resp.Header.Get("Content-Type") != "video/mp4" {
		t.Errorf("segment: %d %q %q", resp.StatusCode, resp.Header.Get("Cache-Control"), resp.Header.Get("Content-Type"))
	}
	ok2 := signed(t, testStreamSecret, streamSID, streamAsset, "stream-2", now)
	if resp, _ := get(t, base+ok2+"master.m3u8"); resp.StatusCode != 200 {
		t.Errorf("stream-2: %d", resp.StatusCode)
	}
	if resp, body := get(t, base+ok2+"v360/1.m4s"); resp.StatusCode != 200 || body != "seg2" {
		t.Errorf("stream-2 segment: %d %q", resp.StatusCode, body)
	}
	for file, ct := range map[string]string{"manifest.mpd": "application/dash+xml", "subs/pl.vtt": "text/vtt"} {
		if resp, _ := get(t, base+ok+file); resp.StatusCode != 200 || resp.Header.Get("Content-Type") != ct || resp.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %q %q", file, resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
		}
	}

	swapDir := strings.TrimSuffix(ok, "stream/") + "stream-2/" // the same link, another directory
	bad := strings.Split(ok, "/")
	bad[3] = "XXXXXXXXXXXXXXXXXXXXXX" // signature
	for name, c := range map[string]struct {
		path string
		want []int
	}{
		"link for stream used on stream-2": {swapDir + "master.m3u8", []int{403}},
		"no token":                         {"/stream/" + streamAsset + "/stream/master.m3u8", []int{404}},
		"bad signature":                    {strings.Join(bad, "/") + "master.m3u8", []int{403}},
		"other asset's signature":          {strings.Replace(signed(t, testStreamSecret, streamSID, streamOther, "stream", now), streamOther, streamAsset, 1) + "master.m3u8", []int{403}},
		"other session's signature":        {strings.Replace(signed(t, testStreamSecret, streamSID2, streamAsset, "stream", now), streamSID2, streamSID, 1) + "master.m3u8", []int{403}},
		"expired":                          {signed(t, testStreamSecret, streamSID, streamAsset, "stream", now.Add(-11*time.Minute)) + "master.m3u8", []int{410}},
		"old dir":                          {strings.TrimSuffix(ok, "stream/") + "stream.old-1/master.m3u8", []int{403, 404}},
		"rung":                             {ok + "../v360.mp4", []int{403, 404}},
		"encoded dots":                     {ok + "%2e%2e/v360.mp4", []int{403, 404}},
		"original":                         {ok + "../../../originals/x.mov", []int{403, 404}},
		// a valid link to a missing or unreadable file: refused, and the error log must not get the link
		"missing file":    {ok + "v360/9.m4s", []int{404}},
		"unreadable file": {ok + "v360/2.m4s", []int{403}},
	} {
		resp, _ := get(t, base+c.path)
		found := false
		for _, w := range c.want {
			found = found || resp.StatusCode == w
		}
		if !found {
			t.Errorf("%s: %d, want %v", name, resp.StatusCode, c.want)
		}
	}
	s, _ := securelink.New(testStreamSecret, 10*time.Minute)
	if resp, _ := get(t, base+s.CheckPath(now)); resp.StatusCode != 200 {
		t.Errorf("check file: %d", resp.StatusCode)
	}

	l := logs()
	if !strings.Contains(l, "sid="+streamSID) || !strings.Contains(l, "asset="+streamAsset) {
		t.Errorf("log lacks sid/asset:\n%s", l)
	}
	if sig := strings.Split(ok, "/")[3]; strings.Contains(l, sig) {
		t.Errorf("log holds a signature %s", sig)
	}
}

// An empty secret in nginx refuses everything, also links signed with it.
func TestNginx_StreamEmptySecretRefuses(t *testing.T) {
	base, _ := testnginx.Start(t, testnginx.Options{Upstream: appStub(), Secret: "", Files: streamFiles()})
	// what nginx would compute with an empty secret: md5("<exp><sid><asset><dir> ")
	link := emptySecretLink(time.Now())
	if resp, _ := get(t, base+link+"master.m3u8"); resp.StatusCode != 403 {
		t.Fatalf("empty secret: %d, want 403", resp.StatusCode)
	}
}

func emptySecretLink(now time.Time) string {
	exp := strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10)
	h := md5.Sum([]byte(exp + streamSID + streamAsset + "stream "))
	return "/stream/" + exp + "/" + base64.RawURLEncoding.EncodeToString(h[:]) + "/" + streamSID + "/" + streamAsset + "/stream/"
}
