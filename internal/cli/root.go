// Package cli wires Toolwright's commands, flags and output together.
// It contains no tool logic: each command calls into internal/tools/* and
// hands the returned structs to internal/output.
package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/version"
)

// globalFlags are the persistent flags every command accepts (PLAN.md §4).
type globalFlags struct {
	JSON       bool
	Plain      bool
	DryRun     bool
	Yes        bool
	Quiet      bool
	Verbose    bool
	ConfigPath string
}

// app is the shared state passed to every command. Holding stdin/stdout/stderr
// here (instead of using os.Stdout directly) lets tests run the whole CLI
// against in-memory buffers.
type app struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	flags  globalFlags
	log    *slog.Logger
}

// Execute runs the CLI with the given arguments and returns the exit code.
// main() is a thin wrapper around this so tests can call it directly.
func Execute(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a := &app{stdin: stdin, stdout: stdout, stderr: stderr, log: slog.New(slog.DiscardHandler)}
	root := newRootCmd(a)
	root.SetArgs(args)
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)

	err := root.ExecuteContext(ctx)
	if err != nil {
		a.reportError(err)
	}
	return apperr.ExitCode(err)
}

func newRootCmd(a *app) *cobra.Command {
	root := &cobra.Command{
		Use:   "tw",
		Short: "Crafted tools for your terminal",
		Long: "Toolwright (tw) is an offline-first CLI that bundles everyday system,\n" +
			"network, dev and ops tools for Debian/Ubuntu.",
		Version: version.Short(),
		// We print errors and usage ourselves so the JSON envelope and exit
		// codes stay consistent; cobra would otherwise print them to stderr.
		SilenceErrors: true,
		SilenceUsage:  true,
		// Giving root an Args validator + RunE means `tw bogus` reaches our
		// validator and becomes a usage error (exit 2) instead of an untyped one.
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error {
			return a.setup()
		},
	}

	pf := root.PersistentFlags()
	pf.BoolVar(&a.flags.JSON, "json", false, "machine-readable JSON output on stdout")
	pf.BoolVar(&a.flags.Plain, "plain", false, "no colors or box drawing (for piping)")
	pf.BoolVar(&a.flags.DryRun, "dry-run", false, "show what would happen, change nothing")
	pf.BoolVarP(&a.flags.Yes, "yes", "y", false, "skip confirmations (the plan is still printed)")
	pf.BoolVarP(&a.flags.Quiet, "quiet", "q", false, "errors only")
	pf.BoolVarP(&a.flags.Verbose, "verbose", "v", false, "debug logs on stderr")
	pf.StringVar(&a.flags.ConfigPath, "config", "", "alternate config file")

	// Unknown or malformed flags are usage errors (exit 2).
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return apperr.Usage("%s", err.Error())
	})

	root.AddCommand(
		newVersionCmd(a),
	)
	return root
}

// setup runs before every command, after flags are parsed.
func (a *app) setup() error {
	if a.flags.Quiet && a.flags.Verbose {
		return apperr.Usage("--quiet and --verbose cannot be used together")
	}
	level := slog.LevelWarn
	switch {
	case a.flags.Verbose:
		level = slog.LevelDebug
	case a.flags.Quiet:
		level = slog.LevelError
	}
	a.log = slog.New(slog.NewTextHandler(a.stderr, &slog.HandlerOptions{Level: level}))
	return nil
}

// reportError prints a failed command's error for humans on stderr.
func (a *app) reportError(err error) {
	msg := err.Error()
	if apperr.CodeOf(err) == apperr.CodePermissionDenied && !strings.Contains(msg, "sudo") {
		msg += " (try sudo)"
	}
	fmt.Fprintf(a.stderr, "tw: %s\n", msg)
	if apperr.CodeOf(err) == apperr.CodeUsage {
		fmt.Fprintln(a.stderr, "Run 'tw --help' for usage.")
	}
}

// usageArgs wraps a cobra argument validator so its errors become usage
// errors (exit 2). This is a "decorator": a function that takes a function
// and returns a new one with extra behavior.
func usageArgs(validate cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := validate(cmd, args); err != nil {
			return apperr.Usage("%s", err.Error())
		}
		return nil
	}
}
