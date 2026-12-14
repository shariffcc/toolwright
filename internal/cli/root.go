// Package cli wires Toolwright's commands, flags and output together.
// It contains no tool logic: each command calls into internal/tools/* and
// hands the returned structs to internal/output.
package cli

import (
	"context"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/brand"
	"github.com/shariffcc/toolwright/internal/config"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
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
	out    *output.Renderer

	tool            string // top-level command name, used as envelope.tool
	envelopeWritten bool   // emit already printed the JSON envelope

	// OS access. Commands pass these to tools instead of touching the OS.
	fs     platform.FS
	runner platform.Runner
	getenv func(string) string

	// Loaded in setup. Errors are kept rather than returned immediately, so
	// `tw version` or `tw config edit` still work with a broken config file;
	// only commands that need the config fail (see a.config()).
	id     platform.Identity
	idErr  error
	cfg    config.Config
	cfgSrc config.Source
	cfgErr error
}

// Execute runs the CLI with the given arguments and returns the exit code.
// main() is a thin wrapper around this so tests can call it directly.
func Execute(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return execute(ctx, &app{
		stdin: stdin, stdout: stdout, stderr: stderr,
		tool:   "tw",
		log:    slog.New(slog.DiscardHandler),
		fs:     platform.OSFS{},
		runner: platform.ExecRunner{},
		getenv: os.Getenv,
	}, args)
}

// execute runs the command tree on a prepared app. Tests call it with a
// fake runner and filesystem to drive commands built on systemd or apt.
func execute(ctx context.Context, a *app, args []string) int {
	root := newRootCmd(a)
	root.SetArgs(args)
	root.SetIn(a.stdin)
	root.SetOut(a.stdout)
	root.SetErr(a.stderr)

	err := root.ExecuteContext(ctx)
	// tw run exits with the saved command's own exit status (PLAN §4).
	if code, ok := runExitStatus(err); ok {
		return code
	}
	if err != nil {
		if a.out == nil {
			// Flag parsing failed before setup ran, so build a renderer now.
			// The --json flag may not have been parsed, so look for it by hand.
			a.flags.JSON = a.flags.JSON || slices.Contains(args, "--json")
			a.out = a.newRenderer("auto")
		}
		a.reportError(err)
	}
	return apperr.ExitCode(err)
}

func newRootCmd(a *app) *cobra.Command {
	root := &cobra.Command{
		Use:   "tw",
		Short: "All-in-one toolkit for Debian Linux",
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
			a.printBanner(brand.Tagline)
			return cmd.Help()
		},
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			a.tool = toolName(cmd)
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

	// We provide our own `completion` command (bash/zsh/fish, consistent
	// errors and --json), so cobra's built-in one is turned off.
	root.CompletionOptions.DisableDefaultCmd = true

	// Unknown or malformed flags are usage errors (exit 2).
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return apperr.Usage("%s", err.Error())
	})

	root.AddCommand(
		newVersionCmd(a),
		newConfigCmd(a),
		newCompletionCmd(a),
		newDoctorCmd(a),
		newSysCmd(a),
		newPortsCmd(a),
		newSSLCmd(a),
		newReposCmd(a),
		newEnvCmd(a),
		newDiskCmd(a),
		newCleanCmd(a),
		newBootCmd(a),
		newAuditCmd(a),
		newProcCmd(a),
		newServiceCmd(a),
		newCronCmd(a),
		newUpdatesCmd(a),
		newDockerCmd(a),
		newMCPCmd(a),
		// v1.2
		newLogsCmd(a),
		newSSHCmd(a),
		newNetCmd(a),
		newDNSCmd(a),
		newHTTPCmd(a),
		newSaveCmd(a),
		newRunCmd(a),
		newSavedCmd(a),
		newHistoryCmd(a),
		newDupesCmd(a),
		newSnapshotCmd(a),
		newShareCmd(a),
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

	a.id, a.idErr = platform.CurrentIdentity(platform.SystemIdentityDeps())
	path, explicit := a.flags.ConfigPath, a.flags.ConfigPath != ""
	if !explicit {
		path = config.DefaultPath(a.id, a.getenv)
	}
	a.cfg, a.cfgSrc, a.cfgErr = config.Load(a.fs, path, explicit)

	color := "auto"
	if a.cfgErr == nil {
		color = a.cfg.General.Color
	}
	a.out = a.newRenderer(color)
	a.log.Debug("setup", "config", a.cfgSrc.Path, "config_exists", a.cfgSrc.Exists,
		"home", a.id.Home, "sudo_user", a.id.SudoUser, "output", a.out.Mode().String())
	return nil
}

// config returns the loaded configuration, or the error that loading hit.
func (a *app) config() (config.Config, error) {
	if a.cfgErr != nil {
		return a.cfg, a.cfgErr
	}
	return a.cfg, nil
}

// toolName returns the top-level command name ("ports" for `tw ports kill`).
func toolName(cmd *cobra.Command) string {
	for cmd.HasParent() && cmd.Parent().HasParent() {
		cmd = cmd.Parent()
	}
	if !cmd.HasParent() {
		return "tw"
	}
	return cmd.Name()
}

// reportError reports a failed command: as an error envelope on stdout in
// --json mode (unless emit already wrote one), otherwise on stderr.
func (a *app) reportError(err error) {
	if a.out.Mode() == output.ModeJSON {
		if !a.envelopeWritten {
			env := output.NewEnvelope(a.tool, version.Short(), nil, nil, err)
			_ = output.WriteJSON(a.stdout, env) // nowhere left to report a write failure
		}
		return
	}
	msg := err.Error()
	if apperr.CodeOf(err) == apperr.CodePermissionDenied && !strings.Contains(msg, "sudo") {
		msg += " (try sudo)"
	}
	a.out.Error("%s", msg)
	if apperr.CodeOf(err) == apperr.CodeUsage {
		a.out.Note("run 'tw --help' for usage")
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
