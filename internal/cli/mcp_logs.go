package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/config"
	"github.com/shariffcc/toolwright/internal/mcpserver"
	"github.com/shariffcc/toolwright/internal/tools/logs"
)

// logsMCPMaxLines caps what the MCP logs tool returns (PLAN.md §5.7).
const logsMCPMaxLines = 200

// logsSystemDir is the folder whose files the MCP logs tool always reads.
const logsSystemDir = "/var/log"

type logsInput struct {
	Sources []string `json:"sources" jsonschema:"systemd units (nginx or unit:nginx) or log files under /var/log or a folder in [mcp] logs_allow"`
	Lines   int      `json:"lines,omitempty" jsonschema:"last lines per source (default 50, at most 200)"`
	Grep    string   `json:"grep,omitempty" jsonschema:"only lines matching this regular expression (Go syntax)"`
	Since   string   `json:"since,omitempty" jsonschema:"only lines newer than this, e.g. 30m, 1h, 2d"`
	Level   string   `json:"level,omitempty" jsonschema:"only this priority and worse: emerg, alert, crit, err, warning, notice, info, debug (for files a keyword guess)"`
	User    bool     `json:"user,omitempty" jsonschema:"units are the user's own services (systemctl --user)"`
}

// registerLogsTools adds the read-only logs tool: no follow (it never
// ends), at most 200 lines, and only files in allowed folders.
func registerLogsTools(srv *mcpserver.Server, t *app, cfg config.Config, _ bool) {
	mcpserver.Add(srv, mcpserver.Spec{
		Name: "logs",
		Description: "Last lines of systemd units' journal and log files, merged by time (at most 200 lines). " +
			"Files must be under /var/log or a folder in [mcp] logs_allow. Filters: grep (regexp), since (e.g. 1h), " +
			"level (journal priority; for files the words error, fatal, panic, crit).",
	}, func(ctx context.Context, in logsInput) mcpserver.Outcome {
		rep, warnings, err := t.logsForMCP(ctx, cfg, in)
		return mcpserver.Outcome{Data: rep, Warnings: warnings, Err: err}
	})
}

func (a *app) logsForMCP(ctx context.Context, cfg config.Config, in logsInput) (logs.Report, []string, error) {
	if len(in.Sources) == 0 {
		return logs.Report{}, nil, apperr.Usage("give at least one source: a unit or a log file")
	}
	srcs, err := logsSources(in.Sources, in.User)
	if err != nil {
		return logs.Report{}, nil, err
	}
	for i, s := range srcs {
		if s.Kind != logs.KindFile {
			continue
		}
		// Read the resolved path, not the one given: a symlink cannot be
		// swapped to point elsewhere between the check and the read.
		real, err := a.logsAllowed(cfg, s.Path)
		if err != nil {
			return logs.Report{}, nil, err
		}
		srcs[i].Path = real
	}
	lines := in.Lines
	if lines == 0 {
		lines = logs.DefaultLines
	}
	lines = min(lines, logsMCPMaxLines)
	opts, err := logsOptions(logsFlags{lines: lines, grep: in.Grep, since: in.Since, level: in.Level})
	if err != nil {
		return logs.Report{}, nil, err
	}
	d, err := a.logsDeps(srcs)
	if err != nil {
		return logs.Report{}, nil, err
	}
	d.Stream = nil                 // never follow over MCP
	d.Open = a.logsMCPOpen(cfg)    // re-check where the opened file really is
	opts.MaxScan = logs.MCPMaxScan // a grep that matches nothing reads 16 MiB, not the whole file
	rep, warnings, err := logs.Run(ctx, d, srcs, opts)
	if n := len(rep.Entries); n > logsMCPMaxLines {
		rep.Entries = rep.Entries[n-logsMCPMaxLines:]
		warnings = append(warnings, fmt.Sprintf("showing the last %d of %d lines", logsMCPMaxLines, n))
	}
	return rep, warnings, err
}

// logsAllowed resolves a file (~, relative path, symlinks) and accepts it
// only inside /var/log or a folder in [mcp] logs_allow, both resolved too.
// A symlink in an allowed folder that points outside it is refused. This
// check gives clear errors early; logsMCPOpen repeats it on the opened
// file, which is what really counts.
func (a *app) logsAllowed(cfg config.Config, path string) (string, error) {
	abs, err := filepath.Abs(a.id.ExpandHome(path))
	if err != nil {
		return "", apperr.Usage("%s: %v", path, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", apperr.Usage("%s: no such file", path)
	}
	if !logsUnder(a.logsAllowRoots(cfg), real) {
		return "", logsOutsideErr(path)
	}
	return real, nil
}

// logsMCPOpen returns the opener the MCP logs tool reads files with. A
// path checked first and opened later can be swapped in between (a
// folder on the way replaced by a symlink), so the check is made again
// on the opened file itself: /proc/self/fd/N names the file the
// descriptor really points to, and only that descriptor is read.
func (a *app) logsMCPOpen(cfg config.Config) func(string) (*os.File, error) {
	return func(path string) (*os.File, error) {
		f, err := logs.OpenLog(path)
		if err != nil {
			return nil, err
		}
		real, err := logsFDPath(f)
		if err != nil || !logsUnder(a.logsAllowRoots(cfg), real) {
			_ = f.Close() // read-only: nothing to lose on close
			return nil, logsOutsideErr(path)
		}
		return f, nil
	}
}

// logsFDPath reads the path of an open file from /proc/self/fd. SyscallConn
// gives the descriptor without f.Fd(), which would switch the file to
// blocking mode.
func logsFDPath(f *os.File) (string, error) {
	rc, err := f.SyscallConn()
	if err != nil {
		return "", err
	}
	var target string
	var linkErr error
	if err := rc.Control(func(fd uintptr) {
		target, linkErr = os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(fd), 10))
	}); err != nil {
		return "", err
	}
	return target, linkErr
}

// logsAllowRoots are /var/log and [mcp] logs_allow with symlinks resolved;
// folders that do not exist are left out (they hold nothing).
func (a *app) logsAllowRoots(cfg config.Config) []string {
	var roots []string
	for _, dir := range append([]string{logsSystemDir}, cfg.MCP.LogsAllow...) {
		if root, err := filepath.EvalSymlinks(a.id.ExpandHome(dir)); err == nil {
			roots = append(roots, root)
		}
	}
	return roots
}

// logsUnder reports whether path lies inside one of roots.
func logsUnder(roots []string, path string) bool {
	for _, root := range roots {
		// Rel gives ".." (or "../...") when path is outside root.
		if rel, err := filepath.Rel(root, path); err == nil && rel != ".." &&
			!strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func logsOutsideErr(path string) error {
	return apperr.Usage("%s is outside /var/log and [mcp] logs_allow; over MCP, logs only reads files there "+
		"(add a folder with `tw config edit`)", path)
}
