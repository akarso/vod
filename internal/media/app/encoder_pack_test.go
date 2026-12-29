package app_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

// reserved is the directory the fake store reserves by default.
const reserved = "stream-1"

func (r *rig) streamPublished() bool {
	_, err := os.Stat(filepath.Join(r.dir, "encoded", assetID, reserved, "master.m3u8"))
	return err == nil
}

func (r *rig) hasEncodedFile(f string) bool {
	_, err := os.Stat(filepath.Join(r.dir, "encoded", assetID, f))
	return err == nil
}

// renditionsOf is what encoding p stores: the fake's sizes for each rung.
func renditionsOf(t *testing.T, tl *fakeTools, p domain.Probe) []domain.Rendition {
	t.Helper()
	var out []domain.Rendition
	for _, rg := range domain.Ladder(p.Width, p.Height) {
		o, err := tl.Output(context.Background(), domain.RungFile(rg))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, domain.Rendition{Name: rg.Name, Width: o.Width, Height: o.Height, BitrateK: rg.BitrateK})
	}
	return out
}

// asEncoded makes the claimed asset one encoded earlier, with its files
// in encoded/<id> when withFiles.
func (r *rig) asEncoded(t *testing.T, p domain.Probe, withFiles bool) {
	t.Helper()
	c := r.store.claim
	c.Asset.State = domain.StateEncoded
	c.Asset.DurationMS, c.Asset.Width, c.Asset.Height, c.Asset.HasAudio = p.DurationMS, p.Width, p.Height, p.HasAudio
	c.Renditions = renditionsOf(t, r.tools, p)
	if !withFiles {
		return
	}
	dir := filepath.Join(r.dir, "encoded", assetID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	files := []string{domain.ThumbFile}
	for _, rd := range c.Renditions {
		files = append(files, "v"+rd.Name+".mp4")
	}
	if p.HasAudio {
		files = append(files, domain.AudioFile)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEncoder_UploadedEncodesThenPackages(t *testing.T) {
	r := newRig(t, wide)
	r.tools.run = func(_ context.Context, args []string, progress func(int64, float64)) (string, error) {
		writeOutputs(args)
		if progress != nil {
			progress(wide.DurationMS, 1) // encoding done: not yet the packaging's 0.99
		}
		return "", nil
	}
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"encoded", "ready"}) {
		t.Fatalf("calls = %v", got)
	}
	if !r.hasEncodedFile("v1080.mp4") || !r.hasEncodedFile(domain.AudioFile) || !r.streamPublished() {
		t.Fatal("encoded/<id> lacks the rungs or stream/")
	}
	if r.tools.packs != 1 {
		t.Fatalf("packaged %d times", r.tools.packs)
	}
	var before, after []float64
	for _, p := range r.store.progress {
		if p.encoded {
			after = append(after, p.frac)
		} else {
			before = append(before, p.frac)
		}
	}
	if len(before) == 0 || slices.Max(before) > 0.98 {
		t.Fatalf("progress while encoding = %v, want ≤ 0.98", before)
	}
	if len(after) == 0 || after[len(after)-1] != 0.99 {
		t.Fatalf("progress while packaging = %v, want 0.99", after)
	}
	r.workEmpty(t)
}

func TestEncoder_EncodedPackagesOnly(t *testing.T) {
	r := newRig(t, wide)
	r.asEncoded(t, wide, true)
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"ready"}) {
		t.Fatalf("calls = %v", got)
	}
	if r.tools.runs != 0 || r.tools.packs != 1 {
		t.Fatalf("ffmpeg runs %d, packs %d; want 0, 1", r.tools.runs, r.tools.packs)
	}
	if !r.streamPublished() || !r.hasEncodedFile("v1080.mp4") {
		t.Fatal("stream not published next to the rungs")
	}
	r.workEmpty(t)
}

// Review Focus 2: an encoded asset whose files are gone is encoded again.
func TestEncoder_EncodedWithoutFilesReencodes(t *testing.T) {
	r := newRig(t, wide)
	r.asEncoded(t, wide, false)
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"encoded", "ready"}) {
		t.Fatalf("calls = %v", got)
	}
	if r.tools.runs == 0 || !r.streamPublished() {
		t.Fatalf("ffmpeg runs %d, stream published %v", r.tools.runs, r.streamPublished())
	}
}

func TestEncoder_EncodedWithoutAudioFileReencodes(t *testing.T) {
	r := newRig(t, wide)
	r.asEncoded(t, wide, true)
	if err := os.Remove(filepath.Join(r.dir, "encoded", assetID, domain.AudioFile)); err != nil {
		t.Fatal(err)
	}
	r.step(t, context.Background())
	if r.tools.runs == 0 {
		t.Fatal("packaged without audio.mp4")
	}
}

func TestEncoder_PackagingFails(t *testing.T) {
	r := newRig(t, wide)
	r.tools.pkg = func(context.Context, []string) (string, error) {
		return "Packager error: invalid argument", errors.New("exit status 1")
	}
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"encoded", "fail"}) {
		t.Fatalf("calls = %v", got)
	}
	if c := r.store.last(); c.Code != domain.CodePackaging || !strings.Contains(c.Detail, "invalid argument") {
		t.Fatalf("last call = %+v", c)
	}
	if !r.hasEncodedFile("v1080.mp4") {
		t.Fatal("encoded rungs removed after a packaging failure")
	}
	if r.streamPublished() {
		t.Fatal("stream published")
	}
	r.workEmpty(t)
}

func TestEncoder_StreamCheckFails(t *testing.T) {
	r := newRig(t, wide)
	r.tools.pkg = func(_ context.Context, args []string) (string, error) {
		r.tools.writeStream(args)
		for i, a := range args {
			if a == "--hls_master_playlist_output" {
				_ = os.Remove(filepath.Join(filepath.Dir(args[i+1]), "v360", "3.m4s"))
			}
		}
		return "", nil
	}
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeStreamCheck || !strings.Contains(c.Detail, "v360/3.m4s") {
		t.Fatalf("last call = %+v", c)
	}
	if r.streamPublished() {
		t.Fatal("stream published")
	}
}

// The init and a segment, read together, must give the rendition's size.
func TestEncoder_StreamSegmentWrongSizeFails(t *testing.T) {
	r := newRig(t, wide)
	r.asEncoded(t, wide, true)
	r.tools.output = map[string]app.OutputInfo{"v720.mp4": {Width: 640, Height: 266, DurationMS: wide.VideoMS}}
	r.store.claim.Renditions = renditionsOf(t, &fakeTools{probe: wide}, wide) // sizes as stored
	r.tools.pkg = func(_ context.Context, args []string) (string, error) {
		(&fakeTools{probe: wide}).writeStream(args)
		return "", nil
	}
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeStreamCheck || !strings.Contains(c.Detail, "v720/init.mp4") {
		t.Fatalf("last call = %+v", c)
	}
}

func TestEncoder_SupersededAtReadyDiscardsStream(t *testing.T) {
	r := newRig(t, wide)
	r.store.ready = app.ReadyResult{Superseded: true}
	r.step(t, context.Background())
	if r.encoded() {
		t.Fatal("output of a superseded asset kept")
	}
}

func TestEncoder_SupersededAtMarkEncoded(t *testing.T) {
	r := newRig(t, wide)
	r.store.markSp = true
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"encoded"}) {
		t.Fatalf("calls = %v", got)
	}
	if r.encoded() || r.tools.packs != 0 {
		t.Fatalf("encoded kept %v, packs %d", r.encoded(), r.tools.packs)
	}
}

func TestEncoder_ReadyDeletesReplacedFiles(t *testing.T) {
	r := newRig(t, wide)
	const oldID = "55555555-5555-5555-5555-555555555555"
	oldDir := filepath.Join(r.dir, "encoded", oldID)
	oldOrig := filepath.Join(r.dir, "originals", "old.mov")
	for _, p := range []string{filepath.Join(oldDir, "v360.mp4"), oldOrig} {
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.store.ready = app.ReadyResult{Replaced: []domain.Asset{{ID: oldID, OriginalKey: "originals/old.mov", State: domain.StateSuperseded}}}
	r.step(t, context.Background())
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("replaced encoding: %v", err)
	}
	if _, err := os.Stat(oldOrig); !os.IsNotExist(err) {
		t.Fatalf("replaced original: %v", err)
	}
	if !r.streamPublished() {
		t.Fatal("the new stream went too")
	}
}

// Review Focus 5: a shutdown while packaging releases the job; the next
// attempt finds the asset encoded and only packages.
func TestEncoder_ReleasedDuringPackagingRepackagesOnly(t *testing.T) {
	r := newRig(t, wide)
	ctx, cancel := context.WithCancel(context.Background())
	r.tools.pkg = func(pctx context.Context, _ []string) (string, error) {
		cancel()
		<-pctx.Done()
		return "", errors.New("signal: terminated")
	}
	r.step(t, ctx)
	if got := r.store.ops(); !slices.Equal(got, []string{"encoded", "release"}) {
		t.Fatalf("first attempt: calls = %v", got)
	}
	runs := r.tools.runs
	r.tools.pkg = nil
	r.store.claim = &app.Claimed{
		Job:   domain.Job{ID: jobID, AssetID: assetID, State: domain.JobRunning},
		Asset: domain.Asset{ID: assetID, OriginalKey: "originals/up1.mov", State: domain.StateEncoded, HasAudio: wide.HasAudio, DurationMS: wide.DurationMS},
		Token: token, Renditions: r.store.result.Renditions,
	}
	r.step(t, context.Background())
	if r.tools.runs != runs {
		t.Fatalf("ffmpeg ran again: %d → %d", runs, r.tools.runs)
	}
	if c := r.store.last(); c.Op != "ready" || !r.streamPublished() {
		t.Fatalf("second attempt: last call = %+v, stream %v", c, r.streamPublished())
	}
}

// The stream is published only after the lease is confirmed.
func TestEncoder_LeaseLostBeforeStreamPublish(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Renew, c.Lease = time.Hour, 10*time.Hour })
	r.store.renew = func() (bool, error) {
		if r.tools.packs > 0 {
			return false, app.ErrLeaseLost
		}
		return false, nil
	}
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"encoded"}) {
		t.Fatalf("calls = %v", got)
	}
	if r.streamPublished() {
		t.Fatal("stream published without the lease")
	}
	r.workEmpty(t)
}

func TestEncoder_NoAudioPackagesVideoOnly(t *testing.T) {
	p := wide
	p.HasAudio = false
	r := newRig(t, p)
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "ready" {
		t.Fatalf("last call = %+v", c)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "encoded", assetID, reserved, "audio")); !os.IsNotExist(err) {
		t.Fatalf("audio stream for a silent source: %v", err)
	}
}

// A job that only packages writes a full set of segments: it needs the
// rungs' size free on top of the reserve, like encoding does.
func TestEncoder_PackagingChecksFreeSpace(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.ReserveBytes = 1 << 62 })
	r.asEncoded(t, wide, true)
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeNoSpace {
		t.Fatalf("last call = %+v", c)
	}
	if r.tools.packs != 0 {
		t.Fatalf("packaged %d times without space", r.tools.packs)
	}
}

func streamOut(args []string) string {
	for i, a := range args {
		if a == "--hls_master_playlist_output" {
			return filepath.Dir(args[i+1])
		}
	}
	return ""
}

// Packaging a long show on a slow disk takes minutes: segments being
// written are progress, so the stall watchdog must not fire.
func TestEncoder_SlowPackagingWritingNotStalled(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Stall = 150 * time.Millisecond })
	r.asEncoded(t, wide, true)
	r.tools.pkg = func(_ context.Context, args []string) (string, error) {
		out := streamOut(args)
		for i := range 20 { // 400 ms, a segment every 20 ms
			_ = os.WriteFile(filepath.Join(out, fmt.Sprintf("part-%d", i)), []byte("segment"), 0o600)
			time.Sleep(20 * time.Millisecond)
		}
		for i := range 20 {
			_ = os.Remove(filepath.Join(out, fmt.Sprintf("part-%d", i)))
		}
		r.tools.writeStream(args)
		return "", nil
	}
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "ready" {
		t.Fatalf("last call = %+v, want ready", c)
	}
}

// A packager that writes nothing for the stall limit is stuck.
func TestEncoder_HungPackagerStalls(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Stall = 100 * time.Millisecond })
	r.asEncoded(t, wide, true)
	r.tools.pkg = func(ctx context.Context, _ []string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeStalled {
		t.Fatalf("last call = %+v, want stalled", c)
	}
}

// subsTo is a WebVTT file whose last cue ends at endMS.
func subsTo(endMS int64) domain.Subtitle {
	stamp := func(ms int64) string {
		return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3_600_000, ms/60_000%60, ms/1000%60, ms%1000)
	}
	body := "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nRaz\n\n" + stamp(endMS-1000) + " --> " + stamp(endMS) + "\nKoniec\n"
	return domain.Subtitle{Lang: "pl", Body: body, LastEndMS: endMS}
}

func (r *rig) asReady(t *testing.T, p domain.Probe, withFiles bool) {
	t.Helper()
	r.asEncoded(t, p, withFiles)
	r.store.claim.Asset.State = domain.StateReady
}

func TestEncoder_PacksSubtitles(t *testing.T) {
	r := newRig(t, wide)
	r.asEncoded(t, wide, true)
	sub := subsTo(60_000)
	r.store.subs, r.store.subsRev = []domain.Subtitle{sub}, 3
	var seen string
	r.tools.pkg = func(_ context.Context, args []string) (string, error) {
		for _, a := range args {
			if f, ok := strings.CutPrefix(a, "in="); ok && strings.Contains(a, ",stream=text,") {
				f, _, _ = strings.Cut(f, ",")
				if filepath.Base(f) != "sub-pl.vtt" || strings.HasPrefix(f, filepath.Join(r.dir, "encoded")) {
					t.Errorf("subtitles read from %s", f)
				}
				b, _ := os.ReadFile(f)
				seen = string(b)
			}
		}
		r.tools.writeStream(args)
		return "", nil
	}
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"ready"}) {
		t.Fatalf("calls = %v (last %+v)", got, r.store.last())
	}
	if seen != sub.Body {
		t.Fatalf("packager read %q, want the stored body", seen)
	}
	if r.store.readyRev != 3 {
		t.Fatalf("Ready got rev %d, want 3", r.store.readyRev)
	}
	if !r.hasEncodedFile(filepath.Join(reserved, "text-pl", "index.m3u8")) || r.hasEncodedFile(filepath.Join(reserved, "sub-pl.vtt")) {
		t.Fatal("stream lacks text-pl, or holds the source file")
	}
	r.workEmpty(t)
}

func TestEncoder_RepackOfReadyDoesNotEncode(t *testing.T) {
	r := newRig(t, wide)
	r.asReady(t, wide, true)
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"ready"}) {
		t.Fatalf("calls = %v (last %+v)", got, r.store.last())
	}
	if r.tools.runs != 0 || r.tools.packs != 1 || !r.streamPublished() {
		t.Fatalf("ffmpeg runs %d, packs %d, published %v", r.tools.runs, r.tools.packs, r.streamPublished())
	}
}

func TestEncoder_RepackMissingFilesFails(t *testing.T) {
	r := newRig(t, wide)
	r.asReady(t, wide, false)
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeFilesMissing || !strings.Contains(c.Detail, "media:reencode") {
		t.Fatalf("last call = %+v", c)
	}
	if r.tools.runs != 0 || r.tools.packs != 0 || r.streamPublished() {
		t.Fatalf("ffmpeg runs %d, packs %d, published %v", r.tools.runs, r.tools.packs, r.streamPublished())
	}
}

// Review Focus 4: subtitles longer than the recording keep the old stream.
func TestEncoder_RepackRejectsLongSubtitles(t *testing.T) {
	r := newRig(t, wide)
	r.asReady(t, wide, true)
	r.store.subs = []domain.Subtitle{subsTo(wide.VideoMS + 2000)}
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeStreamCheck || !strings.Contains(c.Detail, "text-pl") {
		t.Fatalf("last call = %+v", c)
	}
	if r.streamPublished() {
		t.Fatal("published a stream that failed its check")
	}
}
