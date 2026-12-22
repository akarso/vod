package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestEncoderCommand_RequiresStorageDir(t *testing.T) {
	var errOut bytes.Buffer
	getenv := func(k string) string { return map[string]string{"VOD_DATABASE_URL": "postgres://x"}[k] }
	if code := run(context.Background(), []string{"encoder"}, &bytes.Buffer{}, &errOut, getenv); code != 1 || !strings.Contains(errOut.String(), "VOD_STORAGE_DIR") {
		t.Fatalf("code %d, stderr %q", code, errOut.String())
	}
}

func TestEncoderCommand_MissingFFmpeg(t *testing.T) {
	var errOut bytes.Buffer
	env := map[string]string{"VOD_DATABASE_URL": "postgres://x", "VOD_STORAGE_DIR": t.TempDir(), "VOD_ENCODER_FFMPEG": "/nonexistent/ffmpeg"}
	if code := run(context.Background(), []string{"encoder"}, &bytes.Buffer{}, &errOut, func(k string) string { return env[k] }); code != 1 || !strings.Contains(errOut.String(), "ffmpeg") {
		t.Fatalf("code %d, stderr %q", code, errOut.String())
	}
}
