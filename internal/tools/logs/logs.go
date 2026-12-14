// Package logs reads the last lines of log files and systemd units' journal,
// merges them by time and follows them (tail -F for files, journalctl -f for
// units). Read-only.
package logs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/units"
)

// DefaultLines is -n's default: lines per source.
const DefaultLines = 50

// GrepFetch is how many journal entries of a unit are searched with --grep.
// The pattern is Go's regexp syntax, so tw filters itself instead of passing
// it to journalctl --grep (PCRE, case-insensitive for lower-case patterns).
const GrepFetch = 10000

// MCPMaxScan is how much of each file the MCP logs tool searches: the
// last 16 MiB.
const MCPMaxScan = 16 << 20

// Source kinds.
const (
	KindFile = "file"
	KindUnit = "unit"
)

// Source is one thing to read: a file or a systemd unit.
type Source struct {
	Name  string `json:"name"` // shown before each line
	Kind  string `json:"kind"` // file or unit
	Path  string `json:"path,omitempty"`
	Unit  string `json:"unit,omitempty"`
	User  bool   `json:"user,omitempty"`  // a unit of the user's own manager
	Lines int    `json:"lines"`           // entries returned
	Error string `json:"error,omitempty"` // why it could not be read
}

// Entry is one log line.
type Entry struct {
	Time    time.Time `json:"time,omitzero"` // absent when the line has no timestamp tw can read
	Source  string    `json:"source"`
	Level   string    `json:"level,omitempty"` // journal priority, or the keyword heuristic for files
	Message string    `json:"message"`
}

// Report is the result of `tw logs` without --follow.
type Report struct {
	Sources []Source `json:"sources"`
	Entries []Entry  `json:"entries"` // merged by time, oldest first
}

// Options select lines. They apply before the last-N cut: -n 20 --grep x
// gives the last 20 lines that match.
type Options struct {
	Lines int            // per source; 0 = DefaultLines
	Grep  *regexp.Regexp // nil = every line
	Since time.Duration  // 0 = no limit
	Level int            // keep this priority and more severe; -1 = all
	// MaxScan caps the bytes read from the end of each file (0 = no
	// limit). The MCP tool sets MCPMaxScan.
	MaxScan int64
}

// Journal is the part of systemd.Client the tool uses.
type Journal interface {
	Journal(ctx context.Context, q systemd.JournalQuery) ([]systemd.Entry, error)
	Available(name string) error
}

// Streamer runs a command that never ends by itself (journalctl -f) and
// calls line for each line of its output, until ctx is cancelled or the
// command exits. platform.Runner cannot do this: it returns the output
// only when the command has finished.
type Streamer func(ctx context.Context, c platform.Cmd, line func([]byte)) error

// Deps is how the tool reaches the system.
type Deps struct {
	Journal Journal
	// JournalReadable: root or the adm/systemd-journal group. System units'
	// logs need it; the user's own units do not.
	JournalReadable bool
	// OwnerUID is set when --user reaches another user's units (tw runs
	// under sudo): they are then selected by unit and uid.
	OwnerUID string
	Stream   Streamer // for --follow on units
	// Open opens a log file; nil = OpenLog. The MCP tool passes one that
	// also checks where the opened file really is.
	Open     func(path string) (*os.File, error)
	Now      func() time.Time // nil = time.Now
	Location *time.Location   // zone of file times without one; nil = Local
	Poll     time.Duration    // how often followed files are checked; 0 = 250ms
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d Deps) loc() *time.Location {
	if d.Location != nil {
		return d.Location
	}
	return time.Local
}

// ResolveSource decides what an argument names: "unit:x" is a unit, a
// path with a "/" or an existing file is a file, and any other name is a
// unit. stat is os.Stat (a parameter so tests need no real files).
func ResolveSource(arg string, user bool, stat func(string) (fs.FileInfo, error)) (Source, error) {
	if name, ok := strings.CutPrefix(arg, "unit:"); ok {
		return unitSource(name, user)
	}
	fi, err := stat(arg)
	if strings.Contains(arg, "/") || err == nil {
		if err == nil && fi.IsDir() {
			if !strings.Contains(arg, "/") {
				return Source{}, apperr.Usage("%s is a directory here: give a log file, or unit:%s for the unit", arg, arg)
			}
			return Source{}, apperr.Usage("%s is a directory: give a log file", arg)
		}
		return Source{Name: arg, Kind: KindFile, Path: arg}, nil
	}
	return unitSource(arg, user)
}

func unitSource(name string, user bool) (Source, error) {
	// Same rule as tw service: journalctl -u expands glob patterns.
	if name == "" || strings.ContainsAny(name, "/ \t\n*?[\\") || strings.HasPrefix(name, "-") {
		return Source{}, apperr.Usage("%q is not a unit name", name)
	}
	return Source{Name: name, Kind: KindUnit, Unit: name, User: user}, nil
}

// ShortNames shows files by their base name when that is unique, so the
// prefix before each line stays short.
func ShortNames(srcs []Source) {
	count := map[string]int{}
	for _, s := range srcs {
		if s.Kind == KindFile {
			count[filepath.Base(s.Path)]++
		}
	}
	for i, s := range srcs {
		if s.Kind == KindFile && count[filepath.Base(s.Path)] == 1 {
			srcs[i].Name = filepath.Base(s.Path)
		}
	}
}

// tailed is what reading one source gives: the entries, and for a file
// the size it had (follow continues from there, so no line is missed).
type tailed struct {
	entries []Entry
	size    int64
	lastAt  time.Time // newest journal entry, where following a unit continues
	limited bool      // the MaxScan cap stopped the search
}

// Run reads the last lines of every source and merges them by time. A
// source that cannot be read is skipped with its error in the report; the
// returned error is then permission_denied or not_found (exit 4 or 1)
// while the readable sources are still shown. Without systemd, units are
// skipped with a warning.
func Run(ctx context.Context, d Deps, srcs []Source, opts Options) (Report, []string, error) {
	rep, _, warnings, err := collect(ctx, d, srcs, opts)
	return rep, warnings, err
}

func collect(ctx context.Context, d Deps, srcs []Source, opts Options) (Report, []tailed, []string, error) {
	if opts.Lines <= 0 {
		opts.Lines = DefaultLines
	}
	rep := Report{Sources: make([]Source, len(srcs)), Entries: []Entry{}}
	copy(rep.Sources, srcs)
	results := make([]tailed, len(srcs))
	var warnings []string
	var firstErr error
	for i := range rep.Sources {
		s := &rep.Sources[i]
		var res tailed
		var err error
		if s.Kind == KindUnit {
			res, err = readUnit(ctx, d, *s, opts)
		} else {
			res, err = readFile(ctx, d, *s, opts)
		}
		switch {
		case systemd.IsUnavailable(err):
			s.Error = err.Error()
			warnings = append(warnings, s.Name+" skipped: "+err.Error())
		case err != nil:
			s.Error = err.Error()
			if firstErr == nil || apperr.CodeOf(err) == apperr.CodePermissionDenied {
				firstErr = err
			}
		}
		if res.limited {
			warnings = append(warnings, fmt.Sprintf("%s: only the last %s were searched", s.Name, units.FormatSize(opts.MaxScan)))
		}
		s.Lines = len(res.entries)
		results[i] = res
	}
	lists := make([][]Entry, len(results))
	for i, r := range results {
		lists[i] = r.entries
	}
	rep.Entries = merge(lists)
	return rep, results, warnings, firstErr
}

// OpenLog opens a log file for reading. O_NONBLOCK makes opening a FIFO
// (a named pipe nobody writes to) return at once instead of waiting for a
// writer; the fstat after the open then refuses anything that is not a
// regular file. Reads from a regular file are not affected by the flag.
func OpenLog(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fileError(path, err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close() // read-only: nothing to lose on close
		return nil, fileError(path, err)
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		if fi.IsDir() {
			return nil, apperr.Usage("%s is a directory: give a log file", path)
		}
		return nil, apperr.Usage("%s is not a regular file", path)
	}
	return f, nil
}

func (d Deps) open(path string) (*os.File, error) {
	if d.Open != nil {
		return d.Open(path)
	}
	return OpenLog(path)
}

// readFile returns the last opts.Lines lines of a file that pass the filters.
func readFile(ctx context.Context, d Deps, s Source, opts Options) (tailed, error) {
	f, err := d.open(s.Path)
	if err != nil {
		return tailed{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return tailed{}, fileError(s.Path, err)
	}
	now, loc := d.now(), d.loc()
	var cutoff time.Time
	if opts.Since > 0 {
		cutoff = now.Add(-opts.Since)
	}
	judge := func(line string) verdict {
		if !cutoff.IsZero() {
			// Logs are written in time order: the first line older than
			// --since ends the search. Lines without a time are kept.
			if t, ok := ParseTimestamp(line, now, loc); ok && t.Before(cutoff) {
				return stop
			}
		}
		if !matches(line, opts) {
			return skip
		}
		return keep
	}
	lines, limited, err := tailLines(ctx, f, fi.Size(), opts.Lines, opts.MaxScan, judge)
	if err != nil {
		if ctx.Err() != nil {
			return tailed{}, err
		}
		return tailed{}, fileError(s.Path, err)
	}
	res := tailed{size: fi.Size(), limited: limited, entries: make([]Entry, 0, len(lines))}
	for _, l := range lines {
		res.entries = append(res.entries, fileEntry(s.Name, l, now, loc))
	}
	return res, nil
}

// matches applies --grep and, for files, the --level keyword heuristic.
func matches(line string, opts Options) bool {
	if opts.Grep != nil && !opts.Grep.MatchString(line) {
		return false
	}
	if opts.Level >= 0 {
		p := GuessLevel(line)
		if p < 0 || p > opts.Level {
			return false
		}
	}
	return true
}

func fileEntry(source, line string, now time.Time, loc *time.Location) Entry {
	e := Entry{Source: source, Message: line, Level: LevelName(GuessLevel(line))}
	if t, ok := ParseTimestamp(line, now, loc); ok {
		e.Time = t
	}
	return e
}

// fileError turns an OS error into tw's error codes.
func fileError(path string, err error) error {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return apperr.Wrap(apperr.CodePermissionDenied, err,
			"cannot read %s: most system logs are readable by root and the adm group (run with sudo, or `sudo usermod -aG adm $USER` and log in again)", path)
	case errors.Is(err, fs.ErrNotExist):
		return apperr.New(apperr.CodeNotFound, "no such file: %s", path)
	}
	return fmt.Errorf("reading %s: %w", path, err)
}

// journalHint is the fix when the system journal cannot be read.
const journalHint = "reading the system journal needs root or the adm or systemd-journal group: run with sudo, " +
	"or `sudo usermod -aG systemd-journal $USER` and log in again"

// unitQuery selects a unit's entries, as tw service does.
func unitQuery(d Deps, s Source, opts Options) systemd.JournalQuery {
	var q systemd.JournalQuery
	switch {
	case s.User && d.OwnerUID != "":
		// journalctl --user-unit matches the caller's own uid; under sudo
		// select the unit's output (_SYSTEMD_USER_UNIT) or the user
		// manager's messages about it (USER_UNIT) with their uid. "+" is OR.
		uid := "_UID=" + d.OwnerUID
		q.Matches = []string{"_SYSTEMD_USER_UNIT=" + s.Unit, uid, "+", "USER_UNIT=" + s.Unit, uid}
	case s.User:
		q.UserUnits = []string{s.Unit}
	default:
		q.Units = []string{s.Unit}
	}
	if opts.Level >= 0 {
		q.Priority = fmt.Sprint(opts.Level) // journalctl: this priority and more severe
	}
	return q
}

// sinceArg is --since for journalctl: seconds before now ("-3600s"), which
// every systemd version reads the same way.
func sinceArg(d time.Duration) string {
	return fmt.Sprintf("-%ds", int64(d.Seconds()))
}

// readUnit returns the last opts.Lines journal entries of a unit.
func readUnit(ctx context.Context, d Deps, s Source, opts Options) (tailed, error) {
	if d.Journal == nil {
		return tailed{}, systemd.ErrUnavailable
	}
	if !s.User && !d.JournalReadable {
		// journalctl would exit 0 and silently show only our own entries.
		return tailed{}, apperr.New(apperr.CodePermissionDenied, "%s: %s", s.Name, journalHint)
	}
	q := unitQuery(d, s, opts)
	q.Lines = opts.Lines
	if opts.Grep != nil {
		q.Lines = GrepFetch
	}
	if opts.Since > 0 {
		q.Since = sinceArg(opts.Since)
	}
	raw, err := d.Journal.Journal(ctx, q)
	if err != nil {
		if systemd.IsUnavailable(err) {
			return tailed{}, err
		}
		return tailed{}, fmt.Errorf("reading the journal of %s: %w", s.Name, err)
	}
	var res tailed
	for _, je := range raw {
		if !je.Time.IsZero() {
			res.lastAt = je.Time
		}
		if opts.Grep != nil && !opts.Grep.MatchString(je.Message) {
			continue
		}
		res.entries = append(res.entries, journalEntry(s.Name, je))
	}
	if len(res.entries) > opts.Lines {
		res.entries = res.entries[len(res.entries)-opts.Lines:]
	}
	return res, nil
}

func journalEntry(source string, je systemd.Entry) Entry {
	return Entry{Time: je.Time, Source: source, Level: LevelName(je.Priority), Message: je.Message}
}

// merge interleaves each source's entries by time, keeping every source's
// own order. A line without a time (a stack trace's continuation) sorts
// with the line before it; leading lines without one with the first dated
// line; a source with no dates at all sorts as oldest. On equal times the
// source given first goes first.
func merge(lists [][]Entry) []Entry {
	keys := make([][]time.Time, len(lists))
	total := 0
	for i, l := range lists {
		keys[i] = sortKeys(l)
		total += len(l)
	}
	out := make([]Entry, 0, total)
	next := make([]int, len(lists)) // next unmerged entry of each list
	for len(out) < total {
		best := -1
		for i, l := range lists {
			if next[i] >= len(l) {
				continue
			}
			if best < 0 || keys[i][next[i]].Before(keys[best][next[best]]) {
				best = i
			}
		}
		out = append(out, lists[best][next[best]])
		next[best]++
	}
	return out
}

func sortKeys(l []Entry) []time.Time {
	keys := make([]time.Time, len(l))
	var last time.Time
	for i, e := range l {
		if !e.Time.IsZero() {
			last = e.Time
		}
		keys[i] = last
	}
	// Leading undated lines take the first date that follows them.
	for i := range keys {
		if !keys[i].IsZero() {
			for j := range i {
				keys[j] = keys[i]
			}
			break
		}
	}
	return keys
}
