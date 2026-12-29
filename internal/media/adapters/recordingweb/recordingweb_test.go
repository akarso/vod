package recordingweb_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/akarso/vod/internal/media/adapters/recordingweb"
	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/admin"
)

type fakeSvc struct {
	rs        app.RecordingStatus
	err       error
	cancelled []string
	retried   [][2]string
	retryErr  error

	subCalls []string // "op title asset lang by"
	subData  []byte
	subErr   error
	subLive  bool // the change queued a repack of the watched recording
}

func (f *fakeSvc) UploadSubtitles(_ context.Context, title, asset, lang string, data []byte, by string) (bool, error) {
	f.subCalls = append(f.subCalls, "upload "+title+" "+asset+" "+lang+" "+by)
	f.subData = data
	return f.subLive, f.subErr
}
func (f *fakeSvc) DeleteSubtitles(_ context.Context, title, asset, lang string) (bool, error) {
	f.subCalls = append(f.subCalls, "delete "+title+" "+asset+" "+lang)
	return f.subLive, f.subErr
}
func (f *fakeSvc) CopySubtitles(_ context.Context, title, asset, by string) (bool, error) {
	f.subCalls = append(f.subCalls, "copy "+title+" "+asset+" "+by)
	return f.subLive, f.subErr
}

func (f *fakeSvc) Status(context.Context, string) (app.RecordingStatus, error) { return f.rs, f.err }
func (f *fakeSvc) CancelJob(_ context.Context, id string) error {
	f.cancelled = append(f.cancelled, id)
	return nil
}
func (f *fakeSvc) RetryJob(_ context.Context, id, by string) error {
	f.retried = append(f.retried, [2]string{id, by})
	return f.retryErr
}

// sameOrigin stands in for identity's check: cross-site requests carry
// Sec-Fetch-Site: cross-site.
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

const asset = "44444444-4444-4444-4444-444444444444"

func setup(t *testing.T, svc *fakeSvc) (http.Handler, string) {
	t.Helper()
	thumbs := t.TempDir()
	w := recordingweb.New(recordingweb.Deps{Service: svc, SameOrigin: sameOrigin,
		Thumb: func(id string) (string, error) {
			if id != asset {
				return "", errors.New("refused")
			}
			return filepath.Join(thumbs, id+".jpg"), nil
		}})
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(admin.WithPrincipal(r.Context(), admin.Principal{ID: "u1"})))
		})
	})
	r.Route("/admin", w.Routes)
	return r, thumbs
}

func do(h http.Handler, method, path string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func running(pct float64, eta int) app.RecordingStatus {
	return app.RecordingStatus{Asset: &domain.Asset{ID: asset, State: domain.StateUploaded},
		Job: &domain.Job{State: domain.JobRunning, Progress: pct, ETASeconds: eta}}
}

func TestStatus_JSON(t *testing.T) {
	h, _ := setup(t, &fakeSvc{rs: running(0.42, 4200)})
	rec := do(h, http.MethodGet, "/admin/titles/t1/recording/status")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, cache %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["status"] != "running" || got["pct"] != float64(42) || got["eta"] != "1 h 10 min" || got["final"] != false || got["encoderDown"] != false {
		t.Fatalf("json = %v", got)
	}
}

// A page left open learns that the encoder stopped answering.
func TestStatus_JSONEncoderDown(t *testing.T) {
	rs := running(0.42, 4200)
	rs.EncoderDown = true
	h, _ := setup(t, &fakeSvc{rs: rs})
	var got map[string]any
	if err := json.Unmarshal(do(h, http.MethodGet, "/admin/titles/t1/recording/status").Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["encoderDown"] != true {
		t.Fatalf("json = %v", got)
	}
}

func TestDescribe(t *testing.T) {
	a := &domain.Asset{ID: asset, State: domain.StateUploaded}
	encoded := &domain.Asset{ID: asset, State: domain.StateEncoded, DurationMS: 7_293_400}
	ready := &domain.Asset{ID: asset, State: domain.StateReady, DurationMS: 7_293_400}
	previous := &domain.Asset{ID: "55555555-5555-5555-5555-555555555555", State: domain.StateReady,
		CreatedAt: time.Date(2026, 12, 20, 21, 30, 0, 0, time.UTC)}
	for name, c := range map[string]struct {
		rs   app.RecordingStatus
		want recordingweb.View
	}{
		"none":   {app.RecordingStatus{}, recordingweb.View{Status: "none", Final: true}},
		"no job": {app.RecordingStatus{Asset: a}, recordingweb.View{Status: "uploaded", Final: true, CanRetry: true}},
		"queued": {app.RecordingStatus{Asset: a, Job: &domain.Job{State: domain.JobQueued}, EncoderDown: true},
			recordingweb.View{Status: "queued", CanCancel: true, EncoderDown: true}},
		"running, cancel asked": {app.RecordingStatus{Asset: a, Job: &domain.Job{State: domain.JobRunning, Progress: 0.1, CancelRequested: true}},
			recordingweb.View{Status: "running", Pct: 10}},
		"running, encoder gone": {app.RecordingStatus{Asset: a, Job: &domain.Job{State: domain.JobRunning, Progress: 0.3}, EncoderDown: true},
			recordingweb.View{Status: "running", Pct: 30, CanCancel: true, EncoderDown: true}},
		"stored as real": {running(float64(float32(0.42)), 0), recordingweb.View{Status: "running", Pct: 42, CanCancel: true}},
		"short eta":      {running(0.995, 30), recordingweb.View{Status: "running", Pct: 99, ETA: "1 min", CanCancel: true}},
		"failed, retryable": {app.RecordingStatus{Asset: a, Job: &domain.Job{State: domain.JobFailed, ErrorCode: domain.CodeFFmpeg, ErrorDetail: "boom"}},
			recordingweb.View{Status: "failed", Final: true, CanRetry: true, ErrorCode: domain.CodeFFmpeg, ErrorDetail: "boom"}},
		"failed, permanent": {app.RecordingStatus{Asset: a, Job: &domain.Job{State: domain.JobFailed, ErrorCode: domain.CodeHDR}},
			recordingweb.View{Status: "failed", Final: true, UploadOther: true, ErrorCode: domain.CodeHDR}},
		"cancelled": {app.RecordingStatus{Asset: a, Job: &domain.Job{State: domain.JobCancelled, ErrorCode: domain.CodeCancelled}},
			recordingweb.View{Status: "cancelled", Final: true, CanRetry: true}},
		"ready": {app.RecordingStatus{
			Asset: ready, Playing: ready,
			Job: &domain.Job{State: domain.JobSucceeded},
			Renditions: []domain.Rendition{{Name: "1080", Width: 1920, Height: 800}, {Name: "720", Width: 1280, Height: 534},
				{Name: "480", Width: 854, Height: 356}, {Name: "360", Width: 640, Height: 266}},
		}, recordingweb.View{Status: "ready", Final: true, Duration: "2:01:33", Qualities: "1080p, 720p, 480p, 360p",
			ThumbURL: "/admin/recordings/" + asset + "/thumb.jpg"}},
		// a 320x180 source is not upscaled: the panel says what it got
		"ready, small source": {app.RecordingStatus{
			Asset:      &domain.Asset{ID: asset, State: domain.StateReady, DurationMS: 60_000},
			Job:        &domain.Job{State: domain.JobSucceeded},
			Renditions: []domain.Rendition{{Name: "360", Width: 320, Height: 180}},
		}, recordingweb.View{Status: "ready", Final: true, Duration: "0:01:00", Qualities: "180p",
			ThumbURL: "/admin/recordings/" + asset + "/thumb.jpg"}},
		// encoded by an old encoder and never packaged: Retry packages it
		"encoded, not packaged": {app.RecordingStatus{Asset: encoded, Job: &domain.Job{State: domain.JobSucceeded}},
			recordingweb.View{Status: "encoded", Final: true, CanRetry: true, Duration: "2:01:33", ThumbURL: "/admin/recordings/" + asset + "/thumb.jpg"}},
		"encoded, no job": {app.RecordingStatus{Asset: encoded},
			recordingweb.View{Status: "encoded", Final: true, CanRetry: true, Duration: "2:01:33", ThumbURL: "/admin/recordings/" + asset + "/thumb.jpg"}},
		// encoded and packaging: still processing
		"encoded, packaging": {app.RecordingStatus{Asset: encoded, Job: &domain.Job{State: domain.JobRunning, Progress: 0.99}},
			recordingweb.View{Status: "running", Pct: 99, CanCancel: true}},
		"encoded, packaging failed": {app.RecordingStatus{Asset: encoded, Job: &domain.Job{State: domain.JobFailed, ErrorCode: domain.CodePackaging, ErrorDetail: "boom"}},
			recordingweb.View{Status: "failed", Final: true, CanRetry: true, ErrorCode: domain.CodePackaging, ErrorDetail: "boom"}},
		"encoded, packaging cancelled": {app.RecordingStatus{Asset: encoded, Job: &domain.Job{State: domain.JobCancelled, ErrorCode: domain.CodeCancelled}},
			recordingweb.View{Status: "cancelled", Final: true, CanRetry: true}},
		// a new upload in progress while viewers watch the previous one
		"new one running, previous playing": {app.RecordingStatus{Asset: a, Job: &domain.Job{State: domain.JobRunning, Progress: 0.5}, Playing: previous},
			recordingweb.View{Status: "running", Pct: 50, CanCancel: true, PlayingSince: "20.12.2026"}},
		"new one failed, previous playing": {app.RecordingStatus{Asset: a, Job: &domain.Job{State: domain.JobFailed, ErrorCode: domain.CodeFFmpeg}, Playing: previous},
			recordingweb.View{Status: "failed", Final: true, CanRetry: true, ErrorCode: domain.CodeFFmpeg, PlayingSince: "20.12.2026"}},
	} {
		if got := recordingweb.Describe(c.rs); got != c.want {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, c.want)
		}
	}
}

func TestCancel_RedirectsAndRequestsCancel(t *testing.T) {
	svc := &fakeSvc{}
	h, _ := setup(t, svc)
	rec := do(h, http.MethodPost, "/admin/titles/t1/recording/cancel")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/titles/t1" || len(svc.cancelled) != 1 || svc.cancelled[0] != "t1" {
		t.Fatalf("code %d, location %q, cancelled %v", rec.Code, rec.Header().Get("Location"), svc.cancelled)
	}
}

func TestRetry_AfterFailedQueues(t *testing.T) {
	svc := &fakeSvc{}
	h, _ := setup(t, svc)
	rec := do(h, http.MethodPost, "/admin/titles/t1/recording/retry")
	if rec.Code != http.StatusSeeOther || len(svc.retried) != 1 || svc.retried[0] != [2]string{"t1", "u1"} {
		t.Fatalf("code %d, retried %v", rec.Code, svc.retried)
	}
}

func TestRetry_WrongStateStill303(t *testing.T) {
	h, _ := setup(t, &fakeSvc{retryErr: domain.ErrJobState})
	if rec := do(h, http.MethodPost, "/admin/titles/t1/recording/retry"); rec.Code != http.StatusSeeOther {
		t.Fatalf("code %d", rec.Code)
	}
	h, _ = setup(t, &fakeSvc{retryErr: errors.New("db down")})
	if rec := do(h, http.MethodPost, "/admin/titles/t1/recording/retry"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("db error: code %d", rec.Code)
	}
}

func TestCancel_CrossSite403(t *testing.T) {
	svc := &fakeSvc{}
	h, _ := setup(t, svc)
	for _, p := range []string{"/admin/titles/t1/recording/cancel", "/admin/titles/t1/recording/retry"} {
		if rec := do(h, http.MethodPost, p, "Sec-Fetch-Site", "cross-site"); rec.Code != http.StatusForbidden {
			t.Errorf("%s: code %d", p, rec.Code)
		}
	}
	if len(svc.cancelled)+len(svc.retried) != 0 {
		t.Fatal("cross-site request acted")
	}
}

func TestThumb(t *testing.T) {
	h, dir := setup(t, &fakeSvc{})
	if rec := do(h, http.MethodGet, "/admin/recordings/"+asset+"/thumb.jpg"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing thumb: %d", rec.Code)
	}
	if err := os.WriteFile(filepath.Join(dir, asset+".jpg"), []byte("\xff\xd8\xffjpeg"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := do(h, http.MethodGet, "/admin/recordings/"+asset+"/thumb.jpg")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("thumb: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := do(h, http.MethodGet, "/admin/recordings/..%2Foriginals/thumb.jpg"); rec.Code != http.StatusNotFound {
		t.Fatalf("bad id: %d", rec.Code)
	}
}
