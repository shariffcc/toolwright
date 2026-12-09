// Command tw is the Toolwright CLI entrypoint.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/shariffcc/toolwright/internal/cli"
)

func main() {
	// NotifyContext returns a context that is cancelled on Ctrl-C (SIGINT) or
	// SIGTERM. Every command receives it, so long scans can stop cleanly
	// instead of being killed mid-way.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Execute(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
