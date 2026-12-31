package main

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/akarso/vod/internal/platform/config"
)

func TestNewPlayback(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	same := func(h http.Handler) http.Handler { return h }
	if _, err := newPlayback(config.Config{StorageDir: t.TempDir(), StreamTTL: 10 * time.Minute}, nil, same, nil, log); err == nil || !strings.Contains(err.Error(), "stream_secret") {
		t.Fatalf("storage without secret: %v", err)
	}
	if w, err := newPlayback(config.Config{StreamTTL: 10 * time.Minute}, nil, same, nil, log); err != nil || w != nil {
		t.Fatalf("no storage: %v, %v (no recordings, no preview)", w, err)
	}
	if w, err := newPlayback(config.Config{StorageDir: t.TempDir(), StreamSecret: strings.Repeat("s", 43), StreamTTL: 10 * time.Minute}, nil, same, nil, log); err != nil || w == nil {
		t.Fatalf("configured: %v, %v", w, err)
	}
}
