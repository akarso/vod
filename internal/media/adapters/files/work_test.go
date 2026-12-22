package files_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/akarso/vod/internal/media/adapters/files"
	"github.com/akarso/vod/internal/media/app"
)

var _ app.WorkFiles = (*files.Storage)(nil)

const (
	job   = "11111111-1111-1111-1111-111111111111"
	tok   = "22222222-2222-2222-2222-222222222222"
	tok2  = "33333333-3333-3333-3333-333333333333"
	asset = "44444444-4444-4444-4444-444444444444"
)

func TestStorage_WorkPublishAndTokens(t *testing.T) {
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	w, err := st.NewWork(job, tok)
	if err != nil {
		t.Fatal(err)
	}
	if w != filepath.Join(dir, "work", job+"-"+tok) {
		t.Fatalf("work dir = %s", w)
	}
	write(t, filepath.Join(w, "v360.mp4"), "first")
	got, err := st.WorkTokens()
	if err != nil || !slices.Equal(got, []string{tok}) {
		t.Fatalf("WorkTokens = %v, %v", got, err)
	}
	if err := st.Publish(w, asset); err != nil {
		t.Fatal(err)
	}
	if exists(w) || !exists(filepath.Join(dir, "encoded", asset, "v360.mp4")) {
		t.Fatal("Publish did not move the directory")
	}
	w2, err := st.NewWork(job, tok2)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(w2, "v720.mp4"), "second")
	if err := st.Publish(w2, asset); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "encoded", asset, "v360.mp4")) || !exists(filepath.Join(dir, "encoded", asset, "v720.mp4")) {
		t.Fatal("second Publish did not replace the first")
	}
	if err := st.DeleteEncoded(asset); err != nil || exists(filepath.Join(dir, "encoded", asset)) {
		t.Fatalf("DeleteEncoded = %v", err)
	}
	if err := st.DeleteEncoded(asset); err != nil {
		t.Fatalf("DeleteEncoded missing = %v", err)
	}
}

func TestStorage_RemoveWork(t *testing.T) {
	dir := t.TempDir()
	st, _ := files.NewStorage(dir)
	w, _ := st.NewWork(job, tok)
	write(t, filepath.Join(w, "x"), "x")
	w2, _ := st.NewWork(job, tok2)
	if err := st.RemoveWork(job, tok); err != nil || exists(w) {
		t.Fatalf("RemoveWork = %v", err)
	}
	if err := st.RemoveWork(job, tok); err != nil {
		t.Fatalf("RemoveWork missing = %v", err)
	}
	if err := st.RemoveWorkToken(tok2); err != nil || exists(w2) {
		t.Fatalf("RemoveWorkToken = %v", err)
	}
}

func TestStorage_WorkRefusesBadIDs(t *testing.T) {
	st, _ := files.NewStorage(t.TempDir())
	for _, c := range [][2]string{{"../x", tok}, {job, "../../etc"}, {"", tok}} {
		if _, err := st.NewWork(c[0], c[1]); err == nil {
			t.Errorf("NewWork(%q, %q) accepted", c[0], c[1])
		}
	}
	if err := st.Publish("/etc", asset); err == nil {
		t.Error("Publish outside work/ accepted")
	}
	if err := st.DeleteEncoded("../originals"); err == nil {
		t.Error("DeleteEncoded(../originals) accepted")
	}
	if _, err := st.OriginalPath("../etc/passwd"); err == nil {
		t.Error("OriginalPath outside originals/ accepted")
	}
}

func TestStorage_OriginalPath(t *testing.T) {
	dir := t.TempDir()
	st, _ := files.NewStorage(dir)
	p, err := st.OriginalPath("originals/up1.mov")
	if err != nil || p != filepath.Join(dir, "originals", "up1.mov") {
		t.Fatalf("OriginalPath = %s, %v", p, err)
	}
	if f, err := st.Free(); err != nil || f <= 0 {
		t.Fatalf("Free = %d, %v", f, err)
	}
}

func TestStorage_EncodedDirs(t *testing.T) {
	dir := t.TempDir()
	st, _ := files.NewStorage(dir)
	w, _ := st.NewWork(job, tok)
	if err := st.Publish(w, asset); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "encoded", "not-an-id", "x"), "x")
	got, err := st.EncodedDirs(t.Context())
	if err != nil || len(got) != 1 || got[0].Key != asset || got[0].ModTime.IsZero() {
		t.Fatalf("EncodedDirs = %+v, %v", got, err)
	}
}

func TestStorage_ThumbPath(t *testing.T) {
	dir := t.TempDir()
	st, _ := files.NewStorage(dir)
	if p, err := st.ThumbPath(asset); err != nil || p != filepath.Join(dir, "encoded", asset, "thumb.jpg") {
		t.Fatalf("ThumbPath = %s, %v", p, err)
	}
	if _, err := st.ThumbPath("../originals"); err == nil {
		t.Fatal("bad id accepted")
	}
}

func TestStorage_PublishStreamReplaces(t *testing.T) {
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := st.EncodedPath(asset)
	if err != nil || enc != filepath.Join(dir, "encoded", asset) {
		t.Fatalf("EncodedPath = %q, %v", enc, err)
	}
	write(t, filepath.Join(enc, "v360.mp4"), "rung")
	for i, body := range []string{"first", "second"} {
		w, err := st.NewWork(job, []string{tok, tok2}[i])
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(w, "stream", "master.m3u8"), body)
		if body == "first" {
			write(t, filepath.Join(w, "stream", "v360", "1.m4s"), "old segment")
		}
		if err := st.PublishStream(filepath.Join(w, "stream"), asset); err != nil {
			t.Fatal(err)
		}
		if exists(filepath.Join(w, "stream")) {
			t.Fatal("stream left in work/")
		}
	}
	b, err := os.ReadFile(filepath.Join(enc, "stream", "master.m3u8"))
	if err != nil || string(b) != "second" {
		t.Fatalf("master = %q, %v", b, err)
	}
	if exists(filepath.Join(enc, "stream", "v360", "1.m4s")) {
		t.Fatal("the earlier stream's files kept")
	}
	entries, _ := os.ReadDir(enc)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"stream", "v360.mp4"}) {
		t.Fatalf("encoded/<id> = %v, want the rung and one stream", names)
	}
}

func TestStorage_PublishStreamRefusesOutsideWork(t *testing.T) {
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	w, err := st.NewWork(job, tok)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(w, "stream", "master.m3u8"), "x")
	for name, src := range map[string]string{
		"not stream":    w,
		"outside":       filepath.Join(t.TempDir(), "stream"),
		"encoded":       filepath.Join(dir, "encoded", asset, "stream"),
		"work/ itself":  filepath.Join(dir, "work", "stream"),
		"dotdot escape": filepath.Join(w, "..", "..", "stream"),
	} {
		if err := st.PublishStream(src, asset); err == nil {
			t.Errorf("%s: PublishStream(%s) = nil", name, src)
		}
	}
	if err := st.PublishStream(filepath.Join(w, "stream"), "../x"); err == nil {
		t.Error("PublishStream to a bad asset id = nil")
	}
}

func TestStorage_DeleteOriginal(t *testing.T) {
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "originals", "up1.mov"), "x")
	if err := st.DeleteOriginal("originals/up1.mov"); err != nil || exists(filepath.Join(dir, "originals", "up1.mov")) {
		t.Fatalf("DeleteOriginal = %v", err)
	}
	if err := st.DeleteOriginal("originals/up1.mov"); err != nil {
		t.Fatalf("DeleteOriginal missing = %v", err)
	}
	if err := st.DeleteOriginal("../etc/passwd"); err == nil {
		t.Fatal("DeleteOriginal outside originals/ = nil")
	}
}
