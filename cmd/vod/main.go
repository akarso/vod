// Command vod is the single VOD platform binary.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"syscall"
	"time"

	"github.com/akarso/vod/internal/platform/config"
	"github.com/akarso/vod/internal/platform/db"
	"github.com/akarso/vod/internal/platform/eventbus"
	"github.com/akarso/vod/internal/platform/version"
)

var errNotImplemented = errors.New("not implemented yet")

type env struct {
	ctx    context.Context
	cfg    config.Config
	args   []string
	stdout io.Writer
	stderr io.Writer
}

type command struct {
	needsDB bool
	run     func(env) error
}

func commands() map[string]command {
	notImpl := func(env) error { return errNotImplemented }
	return map[string]command{
		"version":        {run: func(e env) error { _, err := fmt.Fprintln(e.stdout, version.String()); return err }},
		"serve":          {needsDB: true, run: notImpl},
		"worker":         {needsDB: true, run: runWorker},
		"migrate":        {needsDB: true, run: runMigrate},
		"doctor":         {needsDB: true, run: notImpl},
		"theme:check":    {run: notImpl},
		"theme:fixtures": {run: notImpl},
		"theme:preview":  {run: notImpl},
	}
}

func usage(w io.Writer, cmds map[string]command) {
	names := make([]string, 0, len(cmds))
	for n := range cmds {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintln(w, "usage: vod <command> [args]")
	for _, n := range names {
		fmt.Fprintln(w, "  "+n)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	cmds := commands()
	if len(args) == 0 {
		usage(stderr, cmds)
		return 2
	}
	cmd, ok := cmds[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		usage(stderr, cmds)
		return 2
	}
	load := config.LoadBase
	if cmd.needsDB {
		load = config.Load
	}
	cfg, err := load(getenv("VOD_CONFIG"), getenv)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if err := cmd.run(env{ctx: ctx, cfg: cfg, args: args[1:], stdout: stdout, stderr: stderr}); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Getenv))
}

func runMigrate(e env) error { return db.Migrate(e.ctx, e.cfg.DatabaseURL) }

func runWorker(e env) error {
	pool, err := db.Open(e.ctx, e.cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	bus, err := eventbus.New(pool, time.Now)
	if err != nil {
		return err
	}
	// Module subscriptions are registered here as modules appear.
	return bus.Run(e.ctx)
}
