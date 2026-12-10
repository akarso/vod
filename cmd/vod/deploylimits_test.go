package main

import (
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/eventbus"
)

// The process manager must not SIGKILL the worker before Run has finished its
// drain + cancel phases; keep a margin above the worst case.
const stopMargin = 10 * time.Second

func seconds(t *testing.T, file, pattern string) time.Duration {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(pattern).FindSubmatch(b)
	if m == nil {
		t.Fatalf("%s: pattern %q not found (the worker service must set stop_grace_period in whole seconds, e.g. 45s)", file, pattern)
	}
	n, _ := strconv.Atoi(string(m[1]))
	return time.Duration(n) * time.Second
}

func TestDeployStopLimitsCoverWorkerShutdown(t *testing.T) {
	cfg, err := config.LoadBase("", func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	need := eventbus.WorstCaseStop(cfg.ShutdownTimeout) + stopMargin
	if got := seconds(t, "../../deploy/docker/docker-compose.yml", `(?s)\n  worker:.*?stop_grace_period:\s*(\d+)s`); got < need {
		t.Errorf("compose stop_grace_period = %v, need >= %v", got, need)
	}
	if got := seconds(t, "../../deploy/systemd/vod-worker.service", `TimeoutStopSec=(\d+)`); got < need {
		t.Errorf("systemd TimeoutStopSec = %v, need >= %v", got, need)
	}
}
