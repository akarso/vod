package main

import (
	"errors"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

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
	raw, err := os.ReadFile("../../deploy/docker/docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	got, err := workerStopGrace(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got < need {
		t.Errorf("compose worker stop_grace_period = %v, need >= %v", got, need)
	}
	if got := seconds(t, "../../deploy/systemd/vod-worker.service", `TimeoutStopSec=(\d+)`); got < need {
		t.Errorf("systemd TimeoutStopSec = %v, need >= %v", got, need)
	}
}

// workerStopGrace returns services.worker.stop_grace_period from a compose file.
func workerStopGrace(compose []byte) (time.Duration, error) {
	var doc struct {
		Services map[string]struct {
			StopGrace string `yaml:"stop_grace_period"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(compose, &doc); err != nil {
		return 0, err
	}
	w, ok := doc.Services["worker"]
	if !ok {
		return 0, errors.New("compose: no worker service")
	}
	if w.StopGrace == "" {
		return 0, errors.New("compose: worker service has no stop_grace_period")
	}
	return time.ParseDuration(w.StopGrace)
}

func TestWorkerStopGrace_IgnoresOtherServices(t *testing.T) {
	missing := []byte("services:\n  worker:\n    image: x\n  nginx:\n    stop_grace_period: 99s\n")
	if _, err := workerStopGrace(missing); err == nil {
		t.Fatal("worker without stop_grace_period must be an error even if another service sets one")
	}
	ok := []byte("services:\n    worker:\n        stop_grace_period: 1m\n")
	if d, err := workerStopGrace(ok); err != nil || d != time.Minute {
		t.Fatalf("d=%v err=%v", d, err)
	}
}
