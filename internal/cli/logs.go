package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/tools/logs"
	"github.com/shariffcc/toolwright/internal/units"
)

type logsFlags struct {
	lines  int
	follow bool
	grep   string
	since  string
	level  string
	user   bool
}

// logsJournalReadable reports whether the system journal can be read. It is
// a variable so tests can choose the answer instead of depending on the
// groups of whoever runs them.
var logsJournalReadable = systemd.CanReadSystemJournal

func newLogsCmd(a *app) *cobra.Command {
	var f logsFlags
	cmd := &cobra.Command{
		Use:   "logs <source...>",
		Short: "Last lines of log files and systemd units, merged by time; -f follows them",
		Long: "Show the last lines of each source, merged by time, each prefixed with its\n" +
			"source name. A source is a file, or a systemd unit (unit:nginx, or any name\n" +
			"that is not an existing file). -f follows them: files survive rotation and\n" +
			"truncation. --level for files is a keyword guess (error, fatal, panic, crit).\n" +
			"With --json --follow the output is one JSON object per line (NDJSON).",
		Example: "  tw logs /var/log/syslog nginx\n  tw logs -f unit:myapp /srv/myapp/app.log\n" +
			"  tw logs nginx --since 1h --level error\n  tw logs --user myworker -n 100 --grep timeout",
		Args: usageArgs(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			srcs, err := logsSources(args, f.user)
			if err != nil {
				return err
			}
			opts, err := logsOptions(f)
			if err != nil {
				return err
			}
			d, err := a.logsDeps(srcs)
			if err != nil {
				return err
			}
			if f.follow {
				return a.followLogs(cmd.Context(), d, srcs, opts)
			}
			rep, warnings, err := logs.Run(cmd.Context(), d, srcs, opts)
			return a.emit(result{
				Data:     rep,
				Warnings: warnings,
				Err:      err,
				Human:    func(r *output.Renderer) { renderLogs(r, rep, time.Local) },
			})
		},
	}
	cmd.Flags().IntVarP(&f.lines, "lines", "n", logs.DefaultLines, "last lines per source")
	cmd.Flags().BoolVarP(&f.follow, "follow", "f", false, "keep printing new lines until Ctrl-C")
	cmd.Flags().StringVar(&f.grep, "grep", "", "only lines matching this regular expression (Go syntax)")
	cmd.Flags().StringVar(&f.since, "since", "", "only lines newer than this, e.g. 30m, 1h, 2d")
	cmd.Flags().StringVar(&f.level, "level", "", "only this priority and worse: emerg, alert, crit, err, warning, notice, info, debug")
	cmd.Flags().BoolVar(&f.user, "user", false, "units are your user services (systemctl --user)")
	return cmd
}

// logsSources resolves the arguments; files are shown by base name when
// that is unique.
func logsSources(args []string, userUnits bool) ([]logs.Source, error) {
	srcs := make([]logs.Source, 0, len(args))
	for _, arg := range args {
		s, err := logs.ResolveSource(arg, userUnits, os.Stat)
		if err != nil {
			return nil, err
		}
		srcs = append(srcs, s)
	}
	logs.ShortNames(srcs)
	return srcs, nil
}

// logsOptions checks the filter flags (shared with the MCP logs tool).
func logsOptions(f logsFlags) (logs.Options, error) {
	opts := logs.Options{Lines: f.lines, Level: -1}
	if f.lines < 1 {
		return opts, apperr.Usage("-n must be at least 1")
	}
	if f.grep != "" {
		re, err := regexp.Compile(f.grep)
		if err != nil {
			return opts, apperr.Usage("--grep: %v", err)
		}
		opts.Grep = re
	}
	if f.since != "" {
		d, err := units.ParseDuration(f.since)
		if err != nil || d <= 0 {
			return opts, apperr.Usage("--since: invalid duration %q (examples: 30m, 1h, 2d)", f.since)
		}
		opts.Since = d
	}
	if f.level != "" {
		p, ok := logs.ParseLevel(f.level)
		if !ok {
			return opts, apperr.Usage("--level: unknown level %q (emerg, alert, crit, err, warning, notice, info, debug)", f.level)
		}
		opts.Level = p
	}
	return opts, nil
}

// logsDeps wires the journal, and for --user under sudo the uid whose
// units are meant.
func (a *app) logsDeps(srcs []logs.Source) (logs.Deps, error) {
	d := logs.Deps{
		Journal:         a.systemd(systemd.Scope{}),
		JournalReadable: logsJournalReadable(),
		Stream:          a.logsStreamer(),
	}
	for _, s := range srcs {
		if s.Kind != logs.KindUnit || !s.User {
			continue
		}
		if _, err := userScope(a.id, true); err != nil {
			return d, err
		}
		if a.id.SudoUser != "" {
			u, err := user.Lookup(a.id.SudoUser)
			if err != nil {
				return d, fmt.Errorf("looking up %s: %w", a.id.SudoUser, err)
			}
			d.OwnerUID = u.Uid
		}
		break
	}
	return d, nil
}

// logsStreamRunner is a runner that can also stream a command's output.
// Test fakes implement it; the real runner cannot (platform.Runner returns
// output only when a command ends), so logsExecStream does it for real.
type logsStreamRunner interface {
	Stream(ctx context.Context, c platform.Cmd, line func([]byte)) error
}

func (a *app) logsStreamer() logs.Streamer {
	switch r := a.runner.(type) {
	case logsStreamRunner:
		return r.Stream
	case platform.ExecRunner:
		return logsExecStream
	}
	return nil
}

// logsExecStream runs a command and hands each line of its stdout to line
// as it arrives, until the command exits or ctx is cancelled (which kills
// it).
func logsExecStream(ctx context.Context, c platform.Cmd, line func([]byte)) error {
	// Our own cancel lets us kill the command when we stop reading early.
	runCtx, kill := context.WithCancel(ctx)
	defer kill()
	cmd := exec.CommandContext(runCtx, c.Name, c.Args...)
	cmd.Env = append(cmd.Environ(), c.Env...)
	// stderr is copied by a goroutine that Wait waits for; a leftover child
	// holding the pipe open must not make Wait hang after a kill.
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20) // journal lines can be long
	for sc.Scan() {
		line(sc.Bytes())
	}
	scanErr := sc.Err()
	if scanErr != nil {
		// A line over 16 MiB, or a read error: the command may still be
		// writing, and Wait would wait for it forever. Stop it.
		kill()
	}
	err = cmd.Wait() // after reading to the end, as os/exec requires
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case scanErr != nil:
		return fmt.Errorf("reading %s output: %w", c.Name, scanErr)
	case err != nil && stderr.Len() > 0:
		return fmt.Errorf("%s: %s", c.Name, strings.TrimSpace(stderr.String()))
	}
	return err
}

// followLogs prints lines as they come. With --json each line is one JSON
// object (NDJSON), not the envelope: the one documented exception. Ctrl-C
// is the normal way to stop, so it exits 0.
func (a *app) followLogs(ctx context.Context, d logs.Deps, srcs []logs.Source, opts logs.Options) error {
	jsonMode := a.out.Mode() == output.ModeJSON
	enc := json.NewEncoder(a.stdout) // Encode writes one compact object and a newline
	p := newLogsPrinter(a.out, srcs, time.Local)
	out := logs.Output{
		Entry: func(e logs.Entry) {
			if jsonMode {
				a.envelopeWritten = true // stdout is a stream now: no envelope after it
				_ = enc.Encode(e)
				return
			}
			a.out.Line("%s", p.line(e))
		},
		Warn: func(w string) {
			if jsonMode {
				// a.out drops warnings in JSON mode; stdout is the stream.
				if !a.flags.Quiet {
					fmt.Fprintf(a.stderr, "! %s\n", w)
				}
				return
			}
			a.out.Warn("%s", w)
		},
	}
	err := logs.Follow(ctx, d, srcs, opts, out)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func renderLogs(r *output.Renderer, rep logs.Report, loc *time.Location) {
	p := newLogsPrinter(r, rep.Sources, loc)
	for _, e := range rep.Entries {
		r.Line("%s", p.line(e))
	}
	if len(rep.Entries) == 0 {
		r.Note("no log lines to show")
	}
}

// logsPalette gives each source its own color (basic ANSI colors, which
// every terminal shows).
var logsPalette = []string{"6", "5", "4", "2", "3", "14", "13", "12", "10", "11"}

// logsPrinter formats entries as "source | line".
type logsPrinter struct {
	r      *output.Renderer
	loc    *time.Location
	width  int
	units  map[string]bool // sources that are units: their lines get a time
	colors map[string]lipgloss.Style
}

func newLogsPrinter(r *output.Renderer, srcs []logs.Source, loc *time.Location) *logsPrinter {
	p := &logsPrinter{r: r, loc: loc, units: map[string]bool{}, colors: map[string]lipgloss.Style{}}
	for i, s := range srcs {
		p.width = max(p.width, len(s.Name))
		p.units[s.Name] = s.Kind == logs.KindUnit
		p.colors[s.Name] = lipgloss.NewStyle().Foreground(lipgloss.Color(logsPalette[i%len(logsPalette)]))
	}
	return p
}

func (p *logsPrinter) line(e logs.Entry) string {
	prefix := fmt.Sprintf("%-*s |", p.width, e.Source)
	if p.r.Mode() == output.ModeStyled {
		prefix = p.colors[e.Source].Render(prefix)
	}
	text := e.Message
	// A file's line carries its own time; a journal message does not.
	if p.units[e.Source] && !e.Time.IsZero() {
		text = e.Time.In(p.loc).Format(time.DateTime) + "  " + text
	}
	switch e.Level {
	case "emerg", "alert", "crit", "err":
		text = p.r.Status(output.LevelBad, text)
	case "warning":
		text = p.r.Status(output.LevelWarn, text)
	}
	return prefix + " " + text
}
