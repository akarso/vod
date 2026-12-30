package recordingweb_test

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akarso/vod/internal/media/adapters/recordingweb"
	"github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
)

func TestDescribe_Repacking(t *testing.T) {
	ready := &domain.Asset{ID: asset, State: domain.StateReady, DurationMS: 60_000}
	for _, js := range []domain.JobState{domain.JobQueued, domain.JobRunning} {
		v := recordingweb.Describe(app.RecordingStatus{Asset: ready, Job: &domain.Job{State: js}, Playing: ready})
		if v.Status != "repacking" || v.Final || !v.CanCancel || v.Duration != "0:01:00" {
			t.Errorf("%s: view = %+v", js, v)
		}
	}
}

func TestDescribe_RepackFailed(t *testing.T) {
	ready := &domain.Asset{ID: asset, State: domain.StateReady}
	v := recordingweb.Describe(app.RecordingStatus{Asset: ready, Job: &domain.Job{State: domain.JobFailed, ErrorCode: domain.CodeStreamCheck, ErrorDetail: "text-pl"}})
	if v.Status != "ready" || !v.RepackFailed || !v.CanRetry || !v.Final || v.ErrorCode != domain.CodeStreamCheck || v.ErrorDetail != "text-pl" {
		t.Fatalf("failed repack: %+v", v)
	}
	v = recordingweb.Describe(app.RecordingStatus{Asset: ready, Job: &domain.Job{State: domain.JobCancelled, ErrorCode: domain.CodeCancelled}})
	if !v.RepackFailed || !v.CanRetry {
		t.Fatalf("cancelled repack: %+v", v)
	}
	v = recordingweb.Describe(app.RecordingStatus{Asset: ready, Job: &domain.Job{State: domain.JobSucceeded}})
	if v.Status != "ready" || v.RepackFailed || v.CanRetry {
		t.Fatalf("ready: %+v", v)
	}
}

func postFile(h http.Handler, path, lang string, data []byte, hdr ...string) *httptest.ResponseRecorder {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	_ = mw.WriteField("lang", lang)
	if data != nil {
		fw, _ := mw.CreateFormFile("file", "napisy.vtt")
		_, _ = fw.Write(data)
	}
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, path, &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestUploadSubtitles_Redirects(t *testing.T) {
	const path = "/admin/titles/t1/recording/a1/subtitles"
	for name, c := range map[string]struct {
		err  error
		data []byte
		want string
	}{
		"saved":     {nil, []byte("WEBVTT\n"), "/admin/titles/t1?ok=subtitles_saved#subtitles"},
		"bad file":  {&domain.SubtitleError{Code: domain.SubTiming, Line: 3}, []byte("x"), "/admin/titles/t1?sub_err=timing&sub_line=3#subtitles"},
		"too large": {nil, bytes.Repeat([]byte("x"), domain.MaxSubtitleBytes+128<<10), "/admin/titles/t1?sub_err=too_large&sub_line=0#subtitles"},
		"no file":   {nil, nil, "/admin/titles/t1?sub_err=no_file&sub_line=0#subtitles"},
		"bad lang":  {app.ErrSubtitleLang, []byte("x"), "/admin/titles/t1#subtitles"},
		"stale":     {domain.ErrJobState, []byte("x"), "/admin/titles/t1#subtitles"},
	} {
		svc := &fakeSvc{subErr: c.err}
		h, _ := setup(t, svc)
		rec := postFile(h, path, "pl", c.data)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != c.want {
			t.Errorf("%s: %d → %q, want %q", name, rec.Code, rec.Header().Get("Location"), c.want)
		}
		if name == "saved" && (len(svc.subCalls) != 1 || svc.subCalls[0] != "upload t1 a1 pl u1" || string(svc.subData) != "WEBVTT\n") {
			t.Errorf("calls %v, data %q", svc.subCalls, svc.subData)
		}
		if (name == "too large" || name == "no file") && len(svc.subCalls) != 0 {
			t.Errorf("%s reached the service: %v", name, svc.subCalls)
		}
	}
}

// A change to the recording viewers watch says when they see it.
func TestSubtitles_LiveRedirects(t *testing.T) {
	svc := &fakeSvc{subLive: true}
	h, _ := setup(t, svc)
	if rec := postFile(h, "/admin/titles/t1/recording/a1/subtitles", "pl", []byte("WEBVTT\n")); rec.Header().Get("Location") != "/admin/titles/t1?ok=subtitles_saved_live#subtitles" {
		t.Errorf("upload → %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := do(h, http.MethodPost, "/admin/titles/t1/recording/a1/subtitles/en/delete"); rec.Header().Get("Location") != "/admin/titles/t1?ok=subtitles_deleted_live#subtitles" {
		t.Errorf("delete → %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := do(h, http.MethodPost, "/admin/titles/t1/recording/a1/subtitles/copy"); rec.Header().Get("Location") != "/admin/titles/t1?ok=subtitles_copied_live#subtitles" {
		t.Errorf("copy → %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestDeleteAndCopySubtitles_Redirect(t *testing.T) {
	svc := &fakeSvc{}
	h, _ := setup(t, svc)
	if rec := do(h, http.MethodPost, "/admin/titles/t1/recording/a1/subtitles/en/delete"); rec.Header().Get("Location") != "/admin/titles/t1?ok=subtitles_deleted#subtitles" {
		t.Errorf("delete → %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := do(h, http.MethodPost, "/admin/titles/t1/recording/a1/subtitles/copy"); rec.Header().Get("Location") != "/admin/titles/t1?ok=subtitles_copied#subtitles" {
		t.Errorf("copy → %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if got := strings.Join(svc.subCalls, "; "); got != "delete t1 a1 en; copy t1 a1 u1" {
		t.Errorf("calls = %s", got)
	}
}

func TestSubtitles_CrossSite403(t *testing.T) {
	svc := &fakeSvc{}
	h, _ := setup(t, svc)
	for _, rec := range []*httptest.ResponseRecorder{
		postFile(h, "/admin/titles/t1/recording/a1/subtitles", "pl", []byte("WEBVTT\n"), "Sec-Fetch-Site", "cross-site"),
		do(h, http.MethodPost, "/admin/titles/t1/recording/a1/subtitles/pl/delete", "Sec-Fetch-Site", "cross-site"),
		do(h, http.MethodPost, "/admin/titles/t1/recording/a1/subtitles/copy", "Sec-Fetch-Site", "cross-site"),
	} {
		if rec.Code != http.StatusForbidden {
			t.Errorf("cross-site: %d", rec.Code)
		}
	}
	if len(svc.subCalls) != 0 {
		t.Errorf("calls = %v", svc.subCalls)
	}
}

func TestSubtitleWarning(t *testing.T) {
	ready := &domain.Asset{ID: "a0", State: domain.StateReady}
	newer := &domain.Asset{ID: "a1", State: domain.StateUploaded}
	pl := []domain.SubtitleInfo{{Lang: "pl", Cues: 3}}
	plEn := []domain.SubtitleInfo{{Lang: "en", Cues: 3}, {Lang: "pl", Cues: 3}}
	for name, c := range map[string]struct {
		rs   app.RecordingStatus
		want string
	}{
		"live, previous had":      {app.RecordingStatus{Asset: ready, Playing: ready, CanCopy: true}, "live"},
		"live, has its own":       {app.RecordingStatus{Asset: ready, Playing: ready, Subtitles: pl}, ""},
		"never had any":           {app.RecordingStatus{Asset: ready, Playing: ready}, ""},
		"processing, watched has": {app.RecordingStatus{Asset: newer, Playing: ready, PlayingSubtitles: pl}, "pending"},
		"processing, has its own": {app.RecordingStatus{Asset: newer, Playing: ready, PlayingSubtitles: pl, Subtitles: pl}, ""},
		"processing, lacks one":   {app.RecordingStatus{Asset: newer, Playing: ready, PlayingSubtitles: plEn, Subtitles: pl}, "pending"},
		"processing, has more":    {app.RecordingStatus{Asset: newer, Playing: ready, PlayingSubtitles: pl, Subtitles: plEn}, ""},
		"watched lost them":       {app.RecordingStatus{Asset: newer, Playing: ready, CanCopyPlaying: true}, "live"},
		"nothing playing":         {app.RecordingStatus{Asset: newer, CanCopy: true}, ""},
	} {
		if got := recordingweb.SubtitleWarning(c.rs); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// Retrying cannot bring missing encoded files back: no Retry, the message
// says to reencode.
func TestDescribe_RepackFilesMissingNoRetry(t *testing.T) {
	rs := app.RecordingStatus{
		Asset: &domain.Asset{ID: "a", State: domain.StateReady},
		Job:   &domain.Job{State: domain.JobFailed, ErrorCode: domain.CodeFilesMissing},
	}
	if v := recordingweb.Describe(rs); !v.RepackFailed || v.CanRetry || v.ErrorCode != domain.CodeFilesMissing {
		t.Errorf("view = %+v", v)
	}
}
