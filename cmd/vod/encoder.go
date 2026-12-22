package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/akarso/vod/internal/media/adapters/ffmpeg"
	mediafiles "github.com/akarso/vod/internal/media/adapters/files"
	mediapg "github.com/akarso/vod/internal/media/adapters/postgres"
	mediaapp "github.com/akarso/vod/internal/media/app"
	"github.com/akarso/vod/internal/media/domain"
	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/db"
	"github.com/akarso/vod/internal/platform/doctor"
	"github.com/akarso/vod/internal/platform/eventbus"
	"github.com/akarso/vod/internal/platform/logx"
)

// Encoder timings: see the S4 encoding design (lease 60 s, renewed every
// 5 s; the queue is polled every 2 s). A job with no progress for 10 min
// fails as stalled.
const (
	encoderPoll  = 2 * time.Second
	encoderRenew = 5 * time.Second
	encoderLease = 60 * time.Second
	encoderStall = 10 * time.Minute
)

// runEncoder runs the encoding queue. It is a process of its own so a CPU
// limit (compose cpuset, systemd AllowedCPUs) covers ffmpeg only.
func runEncoder(e env) error {
	if e.cfg.StorageDir == "" {
		return errors.New("encoder needs storage_dir (VOD_STORAGE_DIR)")
	}
	if err := checkStorageDir(e.cfg); err != nil {
		return err
	}
	tools, err := ffmpeg.New(e.cfg.EncoderFFmpeg, e.cfg.EncoderFFprobe, e.cfg.EncoderPackager)
	if err != nil {
		return err
	}
	st, err := mediafiles.NewStorage(e.cfg.StorageDir)
	if err != nil {
		return err
	}
	pool, err := db.Open(e.ctx, e.cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	bus, err := eventbus.New(pool, time.Now) // the encoder only publishes; the worker delivers
	if err != nil {
		return err
	}
	registerSubscriptions(bus)
	host, _ := os.Hostname()
	log := logx.New(e.cfg.LogLevel)
	enc := mediaapp.NewEncoder(mediapg.NewJobs(pool, bus, time.Now), tools, st, mediaapp.EncoderConfig{
		Owner:        fmt.Sprintf("%s:%d", host, os.Getpid()),
		Preset:       e.cfg.EncodePreset,
		AudioLang:    domain.AudioLang(e.cfg.DefaultLocale),
		ReserveBytes: int64(e.cfg.UploadReserveGB) << 30,
		Concurrency:  e.cfg.EncoderConcurrency,
		Poll:         encoderPoll,
		Renew:        encoderRenew,
		Lease:        encoderLease,
		Stall:        encoderStall,
	}, log)
	log.Info("encoder started", "ffmpeg", tools.Version(e.ctx), "preset", e.cfg.EncodePreset, "concurrency", e.cfg.EncoderConcurrency)
	err = enc.Run(e.ctx)
	log.Info("encoder stopped")
	return err
}

// encoderCheck reports the ffmpeg and packager this process would encode
// with. Only vod encoder needs them, so their absence is information, not
// a failure.
func encoderCheck(ctx context.Context, cfg config.Config) doctor.Check {
	tools, err := ffmpeg.New(cfg.EncoderFFmpeg, cfg.EncoderFFprobe, cfg.EncoderPackager)
	if err != nil {
		return doctor.Check{Name: "encoder", OK: true, Detail: "info: ffmpeg or packager not available in this process (only vod encoder needs them): " + err.Error()}
	}
	return doctor.Check{Name: "encoder", OK: true, Detail: tools.Version(ctx) + ", " + tools.PackagerVersion(ctx) + ", preset " + cfg.EncodePreset}
}
