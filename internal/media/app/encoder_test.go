package app_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akarso/vod/internal/media/adapters/files"
	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

const (
	jobID   = "11111111-1111-1111-1111-111111111111"
	token   = "22222222-2222-2222-2222-222222222222"
	assetID = "44444444-4444-4444-4444-444444444444"
)

type call struct{ Op, Code, Detail string }

// prog is one stored progress, and whether the asset was encoded by then.
type prog struct {
	frac    float64
	encoded bool
}

type fakeStore struct {
	mu       sync.Mutex
	claim    *app.Claimed
	renew    func() (bool, error) // nil: (false, nil)
	markSp   bool                 // MarkEncoded reports superseded
	ready    app.ReadyResult      // what Ready returns
	subs     []domain.Subtitle    // what Subtitles returns
	subsRev  int
	readyRev int    // the revision Ready got
	readyDir string // the directory Ready got
	readyErr error  // what Ready returns after recording the call
	reserve  string // ReserveStreamDir's directory; "": stream-1
	current  string // ReserveStreamDir's current directory
	calls    []call
	progress []prog // what each Renew stored
	result   *app.EncodeResult
	live     map[string]bool
	renewed  chan float64
	expired  int // RequeueExpired reports this many requeued
	requeues atomic.Int32
}

func (s *fakeStore) add(c call) { s.mu.Lock(); s.calls = append(s.calls, c); s.mu.Unlock() }

func (s *fakeStore) ops() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, c := range s.calls {
		out = append(out, c.Op)
	}
	return out
}

func (s *fakeStore) last() call {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		return call{}
	}
	return s.calls[len(s.calls)-1]
}

func (s *fakeStore) RequeueExpired(context.Context) (int, int, error) {
	s.requeues.Add(1)
	return s.expired, 0, nil
}

func (s *fakeStore) Claim(context.Context, string, time.Duration) (*app.Claimed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.claim
	s.claim = nil
	return c, nil
}

func (s *fakeStore) Renew(_ context.Context, _, _ string, p float64, _ int, _ time.Duration) (bool, error) {
	s.mu.Lock()
	s.progress = append(s.progress, prog{p, s.result != nil})
	s.mu.Unlock()
	if s.renewed != nil {
		select {
		case s.renewed <- p:
		default:
		}
	}
	if s.renew == nil {
		return false, nil
	}
	return s.renew()
}

// The writes below fail on a done context, like the database would.

func (s *fakeStore) MarkEncoded(ctx context.Context, _, _ string, r app.EncodeResult) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.add(call{Op: "encoded"})
	s.mu.Lock()
	s.result = &r
	s.mu.Unlock()
	return s.markSp, nil
}

func (s *fakeStore) Subtitles(ctx context.Context, _, _ string) ([]domain.Subtitle, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.subs, s.subsRev, nil
}

func (s *fakeStore) ReserveStreamDir(ctx context.Context, _, _ string) (string, string, error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if s.reserve == "" {
		return "stream-1", s.current, nil
	}
	return s.reserve, s.current, nil
}

func (s *fakeStore) Ready(ctx context.Context, _, _ string, rev int, dir string) (app.ReadyResult, error) {
	if err := ctx.Err(); err != nil {
		return app.ReadyResult{}, err
	}
	s.mu.Lock()
	s.readyRev, s.readyDir = rev, dir
	s.mu.Unlock()
	s.add(call{Op: "ready"})
	if s.readyErr != nil {
		return app.ReadyResult{}, s.readyErr
	}
	return s.ready, nil
}

func (s *fakeStore) Fail(ctx context.Context, _, _, code, detail string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.add(call{Op: "fail", Code: code, Detail: detail})
	return nil
}

func (s *fakeStore) Cancel(ctx context.Context, _, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.add(call{Op: "cancel"})
	return nil
}

func (s *fakeStore) Release(ctx context.Context, _, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.add(call{Op: "release"})
	return nil
}

func (s *fakeStore) LiveTokens(context.Context) (map[string]bool, error) { return s.live, nil }
func (s *fakeStore) Beat(context.Context, string) error                  { return nil }

// fakeTools writes small files for every output ffmpeg would write.
type fakeTools struct {
	probe     domain.Probe
	probeErr  error
	probeHang bool                                                                                    // Probe waits for ctx
	run       func(ctx context.Context, args []string, progress func(int64, float64)) (string, error) // nil: write outputs
	output    map[string]app.OutputInfo                                                               // by file name; default: fits the box
	runs      int
	pkg       func(ctx context.Context, args []string) (string, error) // nil: writeStream
	packs     int
}

func writeOutputs(args []string) {
	for _, a := range args {
		if strings.HasSuffix(a, ".mp4") || strings.HasSuffix(a, ".jpg") {
			_ = os.WriteFile(a, []byte("x"), 0o600)
		}
	}
}

func (t *fakeTools) Probe(ctx context.Context, _ string) (domain.Probe, error) {
	if t.probeHang {
		<-ctx.Done()
		return domain.Probe{}, ctx.Err()
	}
	return t.probe, t.probeErr
}

func (t *fakeTools) Run(ctx context.Context, args []string, progress func(int64, float64)) (string, error) {
	t.runs++
	if t.run != nil {
		return t.run(ctx, args, progress)
	}
	writeOutputs(args)
	if progress != nil {
		progress(t.probe.DurationMS/2, 2)
	}
	return "", nil
}

func (t *fakeTools) Duration(context.Context, string) (int64, error) { return t.probe.DurationMS, nil }

func (t *fakeTools) Package(ctx context.Context, args []string) (string, error) {
	t.packs++
	if t.pkg != nil {
		return t.pkg(ctx, args)
	}
	t.writeStream(args)
	return "", nil
}

// writeStream writes what Shaka Packager would for args: playlists, a
// manifest and 6 s segments, as long as the fake probe says.
func (t *fakeTools) writeStream(args []string) {
	var out string
	for i, a := range args {
		if a == "--hls_master_playlist_output" {
			out = filepath.Dir(args[i+1])
		}
	}
	master := "#EXTM3U\n"
	var variants, sets string
	put := func(name string, ms int64) int {
		_ = os.MkdirAll(filepath.Join(out, name), 0o750)
		_ = os.WriteFile(filepath.Join(out, name, "init.mp4"), []byte("i"), 0o600)
		pl := "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n"
		n := 0
		for left := ms; left > 0; left -= 6000 {
			n++
			pl += fmt.Sprintf("#EXTINF:%.3f,\n%d.m4s\n", float64(min(left, 6000))/1000, n)
			_ = os.WriteFile(filepath.Join(out, name, fmt.Sprintf("%d.m4s", n)), []byte("s"), 0o600)
		}
		_ = os.WriteFile(filepath.Join(out, name, "index.m3u8"), []byte(pl+"#EXT-X-ENDLIST\n"), 0o600)
		return n
	}
	tmpl := func(name string, n int) string {
		return fmt.Sprintf(`<SegmentTemplate media="%s/$Number$.m4s"><SegmentTimeline><S t="0" d="6" r="%d"/></SegmentTimeline></SegmentTemplate>`, name, n-1)
	}
	for _, a := range args {
		if !strings.HasPrefix(a, "in=") {
			continue
		}
		in, _, _ := strings.Cut(strings.TrimPrefix(a, "in="), ",")
		if strings.Contains(a, ",stream=text,") { // segments up to the 6 s boundary after the last cue
			_, rest, _ := strings.Cut(a, "playlist_name=")
			name, _, _ := strings.Cut(rest, "/")
			body, _ := os.ReadFile(in)
			p, _ := domain.ParseSubtitles(body)
			_ = os.MkdirAll(filepath.Join(out, name), 0o750)
			pl := "#EXTM3U\n"
			n := int((p.LastEndMS + 5999) / 6000)
			for i := 1; i <= n; i++ {
				pl += fmt.Sprintf("#EXTINF:6.000,\n%d.vtt\n", i)
				_ = os.WriteFile(filepath.Join(out, name, fmt.Sprintf("%d.vtt", i)), []byte("WEBVTT\n"), 0o600)
			}
			_ = os.WriteFile(filepath.Join(out, name, "index.m3u8"), []byte(pl+"#EXT-X-ENDLIST\n"), 0o600)
			lang := strings.TrimPrefix(name, "text-")
			master += fmt.Sprintf(`#EXT-X-MEDIA:TYPE=SUBTITLES,URI="%s/index.m3u8",GROUP-ID="text",LANGUAGE="%s"`+"\n", name, lang)
			sets += fmt.Sprintf(`<AdaptationSet contentType="text"><Representation><SegmentTemplate media="%s/$Number$.vtt"><SegmentTimeline><S t="0" d="6" r="%d"/></SegmentTimeline></SegmentTemplate></Representation></AdaptationSet>`, name, n-1)
			continue
		}
		name := strings.TrimSuffix(filepath.Base(in), ".mp4")
		if name == "audio" {
			n := put("audio", t.probe.DurationMS)
			master += `#EXT-X-MEDIA:TYPE=AUDIO,URI="audio/index.m3u8",GROUP-ID="audio"` + "\n"
			sets += `<AdaptationSet contentType="audio"><Representation>` + tmpl("audio", n) + `</Representation></AdaptationSet>`
			continue
		}
		o, _ := t.Output(context.Background(), in)
		n := put(name, o.DurationMS)
		variants += fmt.Sprintf("#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=%dx%d\n%s/index.m3u8\n", o.Width, o.Height, name)
		sets += fmt.Sprintf(`<AdaptationSet contentType="video"><Representation width="%d" height="%d">%s</Representation></AdaptationSet>`, o.Width, o.Height, tmpl(name, n))
	}
	_ = os.WriteFile(filepath.Join(out, "master.m3u8"), []byte(master+variants), 0o600)
	_ = os.WriteFile(filepath.Join(out, "manifest.mpd"), []byte(`<MPD><Period>`+sets+`</Period></MPD>`), 0o600)
}

func (t *fakeTools) Output(_ context.Context, path string) (app.OutputInfo, error) {
	if o, ok := t.output[filepath.Base(path)]; ok {
		return o, nil
	}
	name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "v"), ".mp4")
	for _, r := range domain.Ladder(t.probe.Width, t.probe.Height) {
		if r.Name == name {
			// fit the source into the box
			w, h := r.BoxW, r.BoxW*t.probe.Height/t.probe.Width
			if h > r.BoxH {
				w, h = r.BoxH*t.probe.Width/t.probe.Height, r.BoxH
			}
			return app.OutputInfo{Width: w, Height: h, DurationMS: t.probe.VideoMS}, nil
		}
	}
	return app.OutputInfo{}, errors.New("unexpected output " + path)
}

var wide = domain.Probe{DurationMS: 120_000, VideoMS: 120_000, Width: 1920, Height: 800, FrameRate: "24/1", HasAudio: true}

type rig struct {
	enc   *app.Encoder
	store *fakeStore
	tools *fakeTools
	dir   string
	st    *files.Storage
	files *spyFiles
}

// spyFiles is the real storage, recording the deletions and links the
// encoder asks for; link, when set, replaces LinkUnchanged.
type spyFiles struct {
	*files.Storage
	mu    sync.Mutex
	calls []string
	link  func(ctx context.Context, streamDir, assetID, current string, progress func()) (int64, error)
}

func (f *spyFiles) add(c string) { f.mu.Lock(); f.calls = append(f.calls, c); f.mu.Unlock() }

func (f *spyFiles) ops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *spyFiles) LinkUnchanged(ctx context.Context, streamDir, assetID, current string, progress func()) (int64, error) {
	f.add("link:" + current)
	if f.link != nil {
		return f.link(ctx, streamDir, assetID, current, progress)
	}
	return f.Storage.LinkUnchanged(ctx, streamDir, assetID, current, progress)
}

func (f *spyFiles) DeleteStreamDir(assetID, dir string) error {
	f.add("delete_dir:" + dir)
	return f.Storage.DeleteStreamDir(assetID, dir)
}

func (f *spyFiles) DeleteRenditions(assetID string) error {
	f.add("delete_renditions:" + assetID)
	return f.Storage.DeleteRenditions(assetID)
}

func (f *spyFiles) DeleteEncoded(assetID string) error {
	f.add("delete_encoded:" + assetID)
	return f.Storage.DeleteEncoded(assetID)
}

func newRig(t *testing.T, p domain.Probe, opts ...func(*app.EncoderConfig)) *rig {
	t.Helper()
	dir := t.TempDir()
	st, err := files.NewStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	store := &fakeStore{claim: &app.Claimed{
		Job:   domain.Job{ID: jobID, AssetID: assetID, State: domain.JobRunning},
		Asset: domain.Asset{ID: assetID, OriginalKey: "originals/up1.mov"},
		Token: token,
	}}
	tools := &fakeTools{probe: p}
	cfg := app.EncoderConfig{
		Owner: "test", Preset: "veryfast", AudioLang: "pol", Concurrency: 1,
		Poll: 10 * time.Millisecond, Renew: 10 * time.Millisecond, Lease: time.Minute,
	}
	for _, o := range opts {
		o(&cfg)
	}
	spy := &spyFiles{Storage: st}
	enc := app.NewEncoder(store, tools, spy, cfg, nil)
	return &rig{enc: enc, store: store, tools: tools, dir: dir, st: st, files: spy}
}

func (r *rig) step(t *testing.T, ctx context.Context) {
	t.Helper()
	ok, err := r.enc.Step(ctx)
	if err != nil || !ok {
		t.Fatalf("Step = %v, %v", ok, err)
	}
}

func (r *rig) workEmpty(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(r.dir, "work"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("work/ = %v, %v; want empty", entries, err)
	}
}

func (r *rig) encoded() bool {
	_, err := os.Stat(filepath.Join(r.dir, "encoded", assetID))
	return err == nil
}

func TestEncoder_SuccessPublishesAndSucceeds(t *testing.T) {
	r := newRig(t, wide)
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"encoded", "ready"}) {
		t.Fatalf("calls = %v", got)
	}
	res := r.store.result
	if res.Probe != wide || len(res.Renditions) != 4 || res.Renditions[0].Name != "1080" || res.Renditions[0].Width != 1920 ||
		res.Renditions[0].Height != 800 || res.Renditions[0].BitrateK != 5000 || res.Renditions[3].Name != "360" {
		t.Fatalf("result = %+v", res)
	}
	for _, f := range []string{"v1080.mp4", "v360.mp4", "audio.mp4", "thumb.jpg"} {
		if _, err := os.Stat(filepath.Join(r.dir, "encoded", assetID, f)); err != nil {
			t.Error(err)
		}
	}
	r.workEmpty(t)
	if r.tools.runs != 2 {
		t.Fatalf("ffmpeg runs = %d, want 2 (ladder, thumbnail)", r.tools.runs)
	}
}

func TestEncoder_EmptyQueue(t *testing.T) {
	r := newRig(t, wide)
	r.store.claim = nil
	if ok, err := r.enc.Step(context.Background()); ok || err != nil {
		t.Fatalf("Step = %v, %v", ok, err)
	}
}

func TestEncoder_RejectionFailsWithoutEncoding(t *testing.T) {
	p := wide
	p.HDR = true
	r := newRig(t, p)
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeHDR {
		t.Fatalf("last call = %+v", c)
	}
	if r.tools.runs != 0 {
		t.Fatal("ffmpeg ran for a rejected source")
	}
	r.workEmpty(t)
}

func TestEncoder_UnreadableFails(t *testing.T) {
	r := newRig(t, wide)
	r.tools.probeErr = &domain.Rejection{Code: domain.CodeUnreadable, Detail: "moov atom not found"}
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeUnreadable || c.Detail != "moov atom not found" {
		t.Fatalf("last call = %+v", c)
	}
}

func TestEncoder_NoSpaceFails(t *testing.T) {
	p := wide
	p.DurationMS = 1000 * 3600 * 24 * 365 * 50 // a recording no disk can hold
	r := newRig(t, p)
	r.step(t, context.Background())
	c := r.store.last()
	if c.Op != "fail" || c.Code != domain.CodeNoSpace || !strings.Contains(c.Detail, "GB") {
		t.Fatalf("last call = %+v", c)
	}
	if r.tools.runs != 0 {
		t.Fatal("ffmpeg ran without space")
	}
}

// blockingRun waits for ctx like a long ffmpeg run, reporting progress.
func blockingRun(ctx context.Context, _ []string, progress func(int64, float64)) (string, error) {
	progress(30_000, 1.5)
	<-ctx.Done()
	return "killed", ctx.Err()
}

func TestEncoder_CancelStopsFFmpeg(t *testing.T) {
	r := newRig(t, wide)
	r.tools.run = blockingRun
	r.store.renew = func() (bool, error) { return true, nil }
	r.step(t, context.Background())
	if got := r.store.ops(); len(got) != 1 || got[0] != "cancel" {
		t.Fatalf("calls = %v", got)
	}
	r.workEmpty(t)
	if r.encoded() {
		t.Fatal("cancelled job published output")
	}
}

func TestEncoder_RenewReportsProgress(t *testing.T) {
	r := newRig(t, wide)
	r.store.renewed = make(chan float64, 1)
	r.tools.run = blockingRun
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		p := <-r.store.renewed
		for p == 0 {
			p = <-r.store.renewed
		}
		if p < 0.24 || p > 0.26 {
			t.Errorf("progress = %v, want 0.25 (30 s of 120 s)", p)
		}
		cancel()
	}()
	r.step(t, ctx)
}

func TestEncoder_LostLeaseWritesNothing(t *testing.T) {
	r := newRig(t, wide)
	r.tools.run = blockingRun
	r.store.renew = func() (bool, error) { return false, app.ErrLeaseLost }
	r.step(t, context.Background())
	if got := r.store.ops(); len(got) != 0 {
		t.Fatalf("calls after lost lease = %v, want none", got)
	}
	r.workEmpty(t)
}

// An encoder cut off from the database must stop before its lease runs
// out, or a second encoder takes the job and both write.
func TestEncoder_RenewFailingUntilLeaseEndsWritesNothing(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Lease = 200 * time.Millisecond })
	r.tools.run = blockingRun
	r.store.renew = func() (bool, error) { return false, errors.New("connection refused") }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	r.step(t, ctx)
	if ctx.Err() != nil {
		t.Fatal("encoder kept running past its lease")
	}
	if d := time.Since(start); d >= 200*time.Millisecond {
		t.Fatalf("stopped after %v, at or past the 200 ms lease", d)
	}
	if got := r.store.ops(); len(got) != 0 {
		t.Fatalf("calls = %v, want none", got)
	}
	r.workEmpty(t)
}

// The lease is checked once more before the output is published.
func TestEncoder_LeaseLostAtFinishPublishesNothing(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Renew = time.Hour })
	r.store.renew = func() (bool, error) { return false, app.ErrLeaseLost }
	r.step(t, context.Background())
	if got := r.store.ops(); len(got) != 0 {
		t.Fatalf("calls = %v, want none", got)
	}
	if r.encoded() {
		t.Fatal("published without a lease")
	}
	r.workEmpty(t)
}

func TestEncoder_CancelRequestedAtFinishCancels(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Renew = time.Hour })
	r.store.renew = func() (bool, error) { return true, nil }
	r.step(t, context.Background())
	if got := r.store.ops(); len(got) != 1 || got[0] != "cancel" {
		t.Fatalf("calls = %v", got)
	}
	if r.encoded() {
		t.Fatal("cancelled job published output")
	}
}

// Outputs are as long as the picture, not the container: audio may run on.
func TestEncoder_AudioLongerThanPictureSucceeds(t *testing.T) {
	p := wide
	p.VideoMS = 60_000
	r := newRig(t, p)
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "ready" {
		t.Fatalf("last call = %+v", c)
	}
}

// A job requeued from a dead encoder leaves its attempt directory: it is
// removed at once, not at the next hourly sweep.
func TestEncoder_StepSweepsAfterRequeue(t *testing.T) {
	r := newRig(t, wide)
	r.store.claim = nil
	r.store.expired = 1
	dead, err := r.st.NewWork(jobID, "55555555-5555-5555-5555-555555555555")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.enc.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatal("dead attempt kept after requeue")
	}
}

// ffmpeg that stops moving (a stuck read, a looping demuxer) must not hold
// the queue: the lease would be renewed forever.
func TestEncoder_StalledFFmpegFails(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Stall = 100 * time.Millisecond })
	r.tools.run = func(ctx context.Context, _ []string, _ func(int64, float64)) (string, error) {
		<-ctx.Done()
		return "killed", ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.step(t, ctx)
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeStalled {
		t.Fatalf("last call = %+v", c)
	}
	if domain.Permanent(domain.CodeStalled) {
		t.Fatal("stalled must be retryable")
	}
	r.workEmpty(t)
}

func TestEncoder_StalledProbeFails(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Stall = 100 * time.Millisecond })
	r.tools.probeHang = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.step(t, ctx)
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeStalled {
		t.Fatalf("last call = %+v", c)
	}
}

// Progress keeps a slow encode alive past the stall limit.
func TestEncoder_SlowButMovingNotStalled(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Stall = 100 * time.Millisecond })
	r.tools.run = func(ctx context.Context, args []string, progress func(int64, float64)) (string, error) {
		if progress != nil { // the ladder: 300 ms, moving every 20 ms
			for i := range int64(15) {
				progress(i*1000, 1)
				time.Sleep(20 * time.Millisecond)
			}
		}
		writeOutputs(args)
		return "", nil
	}
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "ready" {
		t.Fatalf("last call = %+v", c)
	}
}

// A database blip at the final check is retried, not paid for with a
// full re-encode.
func TestEncoder_FinalCheckRetriesTransientError(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Renew, c.Lease = time.Hour, 10*time.Hour })
	var n atomic.Int32
	r.store.renew = func() (bool, error) {
		if n.Add(1) <= 2 {
			return false, errors.New("connection reset")
		}
		return false, nil
	}
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"encoded", "ready"}) {
		t.Fatalf("calls = %v, renews %d", got, n.Load())
	}
	if !r.encoded() {
		t.Fatal("output not published")
	}
}

// An outage longer than the final-write budget, over before the fence:
// the writes after it still get their full budget.
func TestEncoder_FinalCheckLongOutageThenSucceeds(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) {
		c.Renew, c.Lease, c.FinalWrite = time.Hour, 10*time.Hour, 50*time.Millisecond
	})
	var first atomic.Int64
	r.store.renew = func() (bool, error) {
		first.CompareAndSwap(0, time.Now().UnixNano())
		if time.Since(time.Unix(0, first.Load())) < 150*time.Millisecond {
			return false, errors.New("connection refused")
		}
		return false, nil
	}
	r.step(t, context.Background())
	if got := r.store.ops(); !slices.Equal(got, []string{"encoded", "ready"}) {
		t.Fatalf("calls = %v", got)
	}
}

// Stopping the encoder while the final check retries puts the job back
// at once: not an interruption, no wait for the lease.
func TestEncoder_ShutdownDuringFinalCheckReleases(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Renew, c.Lease = time.Hour, 10*time.Hour })
	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	r.store.renew = func() (bool, error) {
		once.Do(func() { time.AfterFunc(30*time.Millisecond, cancel) })
		return false, errors.New("connection refused")
	}
	r.step(t, ctx)
	if got := r.store.ops(); len(got) != 1 || got[0] != "release" {
		t.Fatalf("calls = %v", got)
	}
	if r.encoded() {
		t.Fatal("published while stopping")
	}
}

// ... but only while the lease is surely still ours.
func TestEncoder_FinalCheckGivesUpAtFence(t *testing.T) {
	r := newRig(t, wide, func(c *app.EncoderConfig) { c.Lease = 200 * time.Millisecond })
	r.store.renew = func() (bool, error) { return false, errors.New("connection refused") }
	start := time.Now()
	r.step(t, context.Background())
	if d := time.Since(start); d >= 200*time.Millisecond {
		t.Fatalf("gave up after %v, past the 200 ms lease", d)
	}
	if got := r.store.ops(); len(got) != 0 || r.encoded() {
		t.Fatalf("calls = %v, encoded %v; want nothing", got, r.encoded())
	}
}

func TestEncoder_ShutdownReleases(t *testing.T) {
	r := newRig(t, wide)
	started := make(chan struct{})
	r.tools.run = func(ctx context.Context, a []string, p func(int64, float64)) (string, error) {
		close(started)
		return blockingRun(ctx, a, p)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	r.step(t, ctx)
	if got := r.store.ops(); len(got) != 1 || got[0] != "release" {
		t.Fatalf("calls = %v", got)
	}
	r.workEmpty(t)
}

func TestEncoder_OutputCheckFails(t *testing.T) {
	for name, bad := range map[string]app.OutputInfo{
		"too big":    {Width: 1920, Height: 1080, DurationMS: 120_000},
		"too short":  {Width: 1920, Height: 800, DurationMS: 115_000},
		"wrong form": {Width: 1440, Height: 800, DurationMS: 120_000},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, wide)
			r.tools.output = map[string]app.OutputInfo{"v1080.mp4": bad}
			r.step(t, context.Background())
			if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeOutputCheck || !strings.Contains(c.Detail, "v1080.mp4") {
				t.Fatalf("last call = %+v", c)
			}
			if r.encoded() {
				t.Fatal("bad output published")
			}
			r.workEmpty(t)
		})
	}
}

func TestEncoder_MissingAudioFails(t *testing.T) {
	r := newRig(t, wide)
	r.tools.run = func(_ context.Context, args []string, _ func(int64, float64)) (string, error) {
		var keep []string
		for _, a := range args {
			if !strings.HasSuffix(a, "audio.mp4") {
				keep = append(keep, a)
			}
		}
		writeOutputs(keep)
		return "", nil
	}
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeOutputCheck {
		t.Fatalf("last call = %+v", c)
	}
}

func TestEncoder_SupersededAtFinishDiscardsOutput(t *testing.T) {
	r := newRig(t, wide)
	r.store.markSp = true
	r.step(t, context.Background())
	if r.encoded() {
		t.Fatal("output of a superseded asset kept")
	}
}

func TestEncoder_FFmpegErrorStoresStderrTail(t *testing.T) {
	r := newRig(t, wide)
	r.tools.run = func(context.Context, []string, func(int64, float64)) (string, error) {
		return "Error while decoding stream #0:0", errors.New("exit status 1")
	}
	r.step(t, context.Background())
	if c := r.store.last(); c.Op != "fail" || c.Code != domain.CodeFFmpeg || !strings.Contains(c.Detail, "decoding stream") {
		t.Fatalf("last call = %+v", c)
	}
	r.workEmpty(t)
}

func TestEncoder_ExpiredLeaseRequeuedAndDeadWorkRemoved(t *testing.T) {
	r := newRig(t, wide)
	dead, err := r.st.NewWork(jobID, "55555555-5555-5555-5555-555555555555")
	if err != nil {
		t.Fatal(err)
	}
	alive, err := r.st.NewWork(jobID, token)
	if err != nil {
		t.Fatal(err)
	}
	r.store.live = map[string]bool{token: true}
	if err := r.enc.SweepWork(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatal("dead attempt kept")
	}
	if _, err := os.Stat(alive); err != nil {
		t.Fatal("live attempt removed")
	}
}

// With two encoders and one dead, the live one requeues the dead one's
// job while it is itself busy for hours.
func TestEncoder_RunRequeuesWhileBusy(t *testing.T) {
	r := newRig(t, wide)
	started := make(chan struct{})
	r.tools.run = func(ctx context.Context, a []string, p func(int64, float64)) (string, error) {
		close(started)
		return blockingRun(ctx, a, p)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.enc.Run(ctx) }()
	<-started
	base := r.store.requeues.Load()
	deadline := time.Now().Add(2 * time.Second)
	for r.store.requeues.Load() < base+3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := r.store.requeues.Load() - base
	cancel()
	<-done
	if got < 3 {
		t.Fatalf("requeues while busy = %d, want at least 3 (one per beat)", got)
	}
}

func TestEncoder_RunStopsOnCancel(t *testing.T) {
	r := newRig(t, wide)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.enc.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(r.store.ops()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	if got := r.store.ops(); !slices.Equal(got, []string{"encoded", "ready"}) {
		t.Fatalf("calls = %v", got)
	}
}
