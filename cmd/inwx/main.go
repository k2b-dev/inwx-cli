package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/k2b-dev/inwx-cli/internal/cli"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	// A closed pipe must not end the process between a write and its check.
	// The failed output is reported like any other one.
	signal.Ignore(syscall.SIGPIPE)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	// After the first Ctrl+C a write is still checked. A second one ends the
	// process immediately.
	context.AfterFunc(ctx, stop)

	os.Exit(cli.Run(ctx, os.Args[1:], os.Stdout, os.Stderr, cli.Options{
		Version: version,
		Commit:  commit,
		Date:    date,
	}))
}
