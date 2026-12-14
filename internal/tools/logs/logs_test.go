package logs

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/testutil"
)

var (
	testNow = time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	plus1   = time.FixedZone("", 3600)
)

func TestParseTimestamp(t *testing.T) {
	tests := []struct {
		line string
		want time.Time
	}{
		{"2026-12-13T13:17:43+0000 box sshd[1]: x", time.Date(2026, 12, 13, 13, 17, 43, 0, time.UTC)},
		{"2026-12-13T13:17:43.250+01:00 app started", time.Date(2026, 12, 13, 13, 17, 43, 250e6, plus1)},
		{"2026-12-13T13:17:43Z level=error msg=x", time.Date(2026, 12, 13, 13, 17, 43, 0, time.UTC)},
		{"2026-12-13 13:17:43,123 ERROR python logging", time.Date(2026, 12, 13, 13, 17, 43, 123e6, time.UTC)},
		{"[2026-12-13 13:17:43] production.ERROR: laravel", time.Date(2026, 12, 13, 13, 17, 43, 0, time.UTC)},
		{"2026/12/13 13:17:43 [error] 12#12: nginx", time.Date(2026, 12, 13, 13, 17, 43, 0, time.UTC)},
		{"Dec 13 13:17:43 box kernel: syslog", time.Date(2026, 12, 13, 13, 17, 43, 0, time.UTC)},
		{"Dec  3 01:02:03 box kernel: padded day", time.Date(2026, 12, 3, 1, 2, 3, 0, time.UTC)},
		{"Dec 31 23:00:00 box last year", time.Date(2025, 12, 31, 23, 0, 0, 0, time.UTC)},
		{`203.0.113.9 - - [13/Dec/2026:13:17:43 +0100] "GET / HTTP/1.1" 200 612`, time.Date(2026, 12, 13, 13, 17, 43, 0, plus1)},
	}
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	for _, tt := range tests {
		got, ok := ParseTimestamp(tt.line, now, time.UTC)
		require.True(t, ok, tt.line)
		assert.True(t, tt.want.Equal(got), "%s: got %s", tt.line, got)
	}
	// Dec 31 is in the future on Jan 2: it was last year.
	got, ok := ParseTimestamp("Dec 31 23:00:00 box x", time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC), time.UTC)
	require.True(t, ok)
	assert.Equal(t, 2026, got.Year())

	for _, line := range []string{"", "plain message", "    at com.example.Foo(Foo.java:12)", "12:00:00 no date", "Version 2026-12-13"} {
		_, ok := ParseTimestamp(line, now, time.UTC)
		assert.False(t, ok, line)
	}
}

func TestGuessAndParseLevel(t *testing.T) {
	for line, want := range map[string]int{
		"level=error msg=boom":            PrioErr,
		"[ERROR] boom":                    PrioErr,
		"E: err happened":                 PrioErr,
		"PANIC: runtime error":            PrioCrit, // the most severe word wins
		"FATAL could not start":           PrioCrit,
		"kernel: CRIT disk":               PrioCrit,
		"WARNING: low disk":               PrioWarning,
		"warn: retrying":                  PrioWarning,
		"0 errors, all fine":              -1,
		"stderr redirected; terrorist":    -1,
		"GET /error-page HTTP/1.1 200 OK": PrioErr, // a keyword heuristic, documented as such
		"info: started":                   -1,
	} {
		assert.Equal(t, want, GuessLevel(line), line)
	}
	for in, want := range map[string]int{"error": 3, "ERR": 3, "warn": 4, "warning": 4, "crit": 2, "fatal": 2, "0": 0, "debug": 7, "info": 6} {
		got, ok := ParseLevel(in)
		assert.True(t, ok, in)
		assert.Equal(t, want, got, in)
	}
	_, ok := ParseLevel("loud")
	assert.False(t, ok)
}

func TestTailLines(t *testing.T) {
	// Lines long enough that the 64 KiB chunks split many of them.
	var buf bytes.Buffer
	for i := range 5000 {
		fmt.Fprintf(&buf, "line %04d %s\r\n", i, strings.Repeat("x", i%97))
		if i%1000 == 0 {
			buf.WriteString("\n") // empty lines are skipped
		}
	}
	buf.WriteString("unterminated last line")
	data := buf.Bytes()
	all := func(string) verdict { return keep }

	got, _, err := tailLines(context.Background(), bytes.NewReader(data), int64(len(data)), 3, 0, all)
	require.NoError(t, err)
	require.Len(t, got, 3)
	assert.True(t, strings.HasPrefix(got[0], "line 4998 "))
	assert.Equal(t, "unterminated last line", got[2])

	got, _, err = tailLines(context.Background(), bytes.NewReader(data), int64(len(data)), 100000, 0, all)
	require.NoError(t, err)
	assert.Len(t, got, 5001)
	assert.Equal(t, "line 0000 ", got[0], "the first line, without its \\r")

	even := func(l string) verdict {
		if strings.HasPrefix(l, "line 3000") {
			return stop
		}
		if strings.HasPrefix(l, "line") && l[8]%2 == 0 {
			return keep
		}
		return skip
	}
	got, _, err = tailLines(context.Background(), bytes.NewReader(data), int64(len(data)), 100000, 0, even)
	require.NoError(t, err)
	assert.Len(t, got, 999, "lines 3002..4998, even only")
	assert.True(t, strings.HasPrefix(got[0], "line 3002"))

	got, _, err = tailLines(context.Background(), bytes.NewReader(nil), 0, 10, 0, all)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestTailLinesMaxScanAndCancel(t *testing.T) {
	var buf bytes.Buffer
	for i := range 20000 {
		fmt.Fprintf(&buf, "line %05d\n", i) // 11 bytes a line
	}
	data := buf.Bytes()
	all := func(string) verdict { return keep }
	got, limited, err := tailLines(context.Background(), bytes.NewReader(data), int64(len(data)), 1e6, 110, all)
	require.NoError(t, err)
	assert.True(t, limited)
	// The last 110 bytes hold 10 lines, but the first could be the cut end
	// of a longer line (no "\n" before it was read), so it is dropped.
	assert.Equal(t, []string{"line 19991", "line 19992", "line 19993", "line 19994",
		"line 19995", "line 19996", "line 19997", "line 19998", "line 19999"}, got)

	_, limited, err = tailLines(context.Background(), bytes.NewReader(data), int64(len(data)), 5, 110, all)
	require.NoError(t, err)
	assert.False(t, limited, "found enough lines before the cap")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = tailLines(ctx, bytes.NewReader(data), int64(len(data)), 1e6, 0, all)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestRunWarnsWhenScanIsCapped(t *testing.T) {
	src := writeFile(t, t.TempDir(), "big.log", strings.Repeat("filler line\n", 2000))
	rep, warnings, err := Run(context.Background(), testDeps(), []Source{src},
		Options{Lines: 5, Level: -1, Grep: regexp.MustCompile("never"), MaxScan: 1 << 10})
	require.NoError(t, err)
	assert.Empty(t, rep.Entries)
	assert.Equal(t, []string{"big.log: only the last 1.0 KiB were searched"}, warnings)
}

// A FIFO nobody writes to must not block: opening it would wait forever
// without O_NONBLOCK, and reading it would too.
func TestRunRefusesFIFOWithoutBlocking(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pipe.log")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	done := make(chan error, 1)
	go func() {
		_, _, err := Run(context.Background(), testDeps(), []Source{{Name: "pipe.log", Kind: KindFile, Path: fifo}}, Options{Level: -1})
		done <- err
	}()
	select {
	case err := <-done:
		assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
		assert.Contains(t, err.Error(), "not a regular file")
	case <-time.After(2 * time.Second):
		t.Fatal("reading a FIFO blocked")
	}
	src, err := ResolveSource(fifo, false, os.Stat)
	require.NoError(t, err)
	assert.Equal(t, KindFile, src.Kind)
}

func TestRunUsesDepsOpen(t *testing.T) {
	src := writeFile(t, t.TempDir(), "a.log", "x\n")
	d := testDeps()
	d.Open = func(string) (*os.File, error) { return nil, apperr.Usage("refused by the opener") }
	_, _, err := Run(context.Background(), d, []Source{src}, Options{Level: -1})
	assert.Contains(t, err.Error(), "refused by the opener")
}

func TestResolveSource(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "app.log")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	stat := func(name string) (fs.FileInfo, error) {
		if name == "nginx" || name == "app.log" { // "./nginx" style names relative to the cwd
			return os.Stat(filepath.Join(dir, name))
		}
		return os.Stat(name)
	}
	tests := []struct {
		arg  string
		user bool
		want Source
	}{
		{file, false, Source{Name: file, Kind: KindFile, Path: file}},
		{"/var/log/missing.log", false, Source{Name: "/var/log/missing.log", Kind: KindFile, Path: "/var/log/missing.log"}},
		{"nginx", false, Source{Name: "nginx", Kind: KindUnit, Unit: "nginx"}},
		{"unit:app.log", true, Source{Name: "app.log", Kind: KindUnit, Unit: "app.log", User: true}},
		{"app.log", false, Source{Name: "app.log", Kind: KindFile, Path: "app.log"}},
	}
	for _, tt := range tests {
		got, err := ResolveSource(tt.arg, tt.user, stat)
		require.NoError(t, err, tt.arg)
		assert.Equal(t, tt.want, got, tt.arg)
	}
	for _, bad := range []string{"unit:", "unit:ssh*", "unit:-x", "two words", dir} {
		_, err := ResolveSource(bad, false, stat)
		assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err), bad)
	}
}

func TestShortNames(t *testing.T) {
	srcs := []Source{
		{Name: "/var/log/a/app.log", Kind: KindFile, Path: "/var/log/a/app.log"},
		{Name: "/var/log/b/app.log", Kind: KindFile, Path: "/var/log/b/app.log"},
		{Name: "/var/log/syslog", Kind: KindFile, Path: "/var/log/syslog"},
		{Name: "nginx", Kind: KindUnit, Unit: "nginx"},
	}
	ShortNames(srcs)
	assert.Equal(t, []string{"/var/log/a/app.log", "/var/log/b/app.log", "syslog", "nginx"},
		[]string{srcs[0].Name, srcs[1].Name, srcs[2].Name, srcs[3].Name})
}

func writeFile(t *testing.T, dir, name, data string) Source {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, []byte(data), 0o600))
	return Source{Name: name, Kind: KindFile, Path: p}
}

func testDeps() Deps {
	return Deps{Now: func() time.Time { return testNow }, Location: time.UTC}
}

func TestRunMergesFilesByTime(t *testing.T) {
	dir := t.TempDir()
	a := writeFile(t, dir, "a.log", "2026-12-13T10:00:00Z a1\n2026-12-13T12:00:00Z a2 ERROR\n    continuation of a2\n2026-12-13T13:00:00Z a3\n")
	b := writeFile(t, dir, "b.log", "untimed first\nDec 13 11:00:00 box b1\nDec 13 12:30:00 box b2 warn\n")
	rep, warnings, err := Run(context.Background(), testDeps(), []Source{a, b}, Options{Lines: 10, Level: -1})
	require.NoError(t, err)
	assert.Empty(t, warnings)

	var got []string
	for _, e := range rep.Entries {
		got = append(got, e.Source+": "+e.Message)
	}
	assert.Equal(t, []string{
		"a.log: 2026-12-13T10:00:00Z a1",
		"b.log: untimed first", // takes b1's time
		"b.log: Dec 13 11:00:00 box b1",
		"a.log: 2026-12-13T12:00:00Z a2 ERROR",
		"a.log:     continuation of a2", // stays with a2
		"b.log: Dec 13 12:30:00 box b2 warn",
		"a.log: 2026-12-13T13:00:00Z a3",
	}, got)
	assert.Equal(t, "err", rep.Entries[3].Level)
	assert.True(t, rep.Entries[4].Time.IsZero(), "no time of its own in the output")
	assert.Equal(t, 4, rep.Sources[0].Lines)
	assert.Equal(t, 3, rep.Sources[1].Lines)
}

func TestRunFilters(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, dir, "app.log", strings.Join([]string{
		"2026-12-13T10:00:00Z old error",
		"2026-12-13T13:10:00Z recent info",
		"no time, an error",
		"2026-12-13T13:20:00Z recent error one",
		"2026-12-13T13:30:00Z recent WARNING",
		"2026-12-13T13:40:00Z recent error two",
	}, "\n")+"\n")
	run := func(opts Options) []string {
		rep, _, err := Run(context.Background(), testDeps(), []Source{src}, opts)
		require.NoError(t, err)
		var msgs []string
		for _, e := range rep.Entries {
			msgs = append(msgs, e.Message)
		}
		return msgs
	}
	assert.Len(t, run(Options{Level: -1}), 6, "default -n 50")
	assert.Equal(t, []string{"2026-12-13T13:40:00Z recent error two"}, run(Options{Lines: 1, Level: -1}))
	assert.Equal(t, []string{"2026-12-13T13:20:00Z recent error one", "2026-12-13T13:40:00Z recent error two"},
		run(Options{Lines: 2, Level: -1, Grep: regexp.MustCompile(`error \w+$`)}), "filters apply before the last-N cut")
	assert.Equal(t, []string{"no time, an error", "2026-12-13T13:20:00Z recent error one", "2026-12-13T13:30:00Z recent WARNING", "2026-12-13T13:40:00Z recent error two"},
		run(Options{Level: PrioWarning, Since: time.Hour}), "unparsable lines are kept by --since; old ones are dropped")
	assert.Len(t, run(Options{Level: PrioErr, Since: time.Hour}), 3)
}

func TestRunFileErrors(t *testing.T) {
	dir := t.TempDir()
	ok := writeFile(t, dir, "ok.log", "fine\n")
	missing := Source{Name: "missing.log", Kind: KindFile, Path: filepath.Join(dir, "missing.log")}
	rep, _, err := Run(context.Background(), testDeps(), []Source{ok, missing}, Options{Level: -1})
	assert.Equal(t, apperr.CodeNotFound, apperr.CodeOf(err))
	assert.Len(t, rep.Entries, 1, "the readable source is still shown")
	assert.Contains(t, rep.Sources[1].Error, "no such file")

	locked := writeFile(t, dir, "locked.log", "secret\n")
	require.NoError(t, os.Chmod(locked.Path, 0o000))
	if _, err := os.ReadFile(locked.Path); err == nil {
		t.Skip("running as root: every file is readable")
	}
	_, _, err = Run(context.Background(), testDeps(), []Source{missing, locked}, Options{Level: -1})
	assert.Equal(t, apperr.CodePermissionDenied, apperr.CodeOf(err), "permission wins over not found")
	assert.Contains(t, err.Error(), "adm")
}

// fakeJournal answers with entries parsed from a fixture.
type fakeJournal struct {
	entries []systemd.Entry
	err     error
	mu      sync.Mutex
	queries []systemd.JournalQuery
}

func (f *fakeJournal) Journal(_ context.Context, q systemd.JournalQuery) ([]systemd.Entry, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	return f.entries, f.err
}

func (f *fakeJournal) Available(string) error {
	if f.err != nil && systemd.IsUnavailable(f.err) {
		return f.err
	}
	return nil
}

func unitFixture(t *testing.T) []systemd.Entry {
	return systemd.ParseJournalJSON(testutil.Fixture(t, "systemd/debian-12/journal-unit-json.json"))
}

func TestRunUnits(t *testing.T) {
	j := &fakeJournal{entries: unitFixture(t)}
	d := testDeps()
	d.Journal, d.JournalReadable = j, true
	src := Source{Name: "twloop", Kind: KindUnit, Unit: "twloop"}

	rep, _, err := Run(context.Background(), d, []Source{src}, Options{Lines: 2, Level: PrioWarning, Since: time.Hour})
	require.NoError(t, err)
	require.Len(t, rep.Entries, 2)
	assert.Equal(t, "twloop.service: Failed with result 'exit-code'.", rep.Entries[1].Message)
	assert.Equal(t, "warning", rep.Entries[1].Level)
	assert.Equal(t, systemd.JournalQuery{Units: []string{"twloop"}, Lines: 2, Since: "-3600s", Priority: "4"}, j.queries[0])

	_, _, err = Run(context.Background(), d, []Source{src}, Options{Lines: 5, Level: -1, Grep: regexp.MustCompile("exited")})
	require.NoError(t, err)
	assert.Equal(t, GrepFetch, j.queries[1].Lines, "grep searches more than -n entries")

	d.OwnerUID = "1000"
	_, _, err = Run(context.Background(), d, []Source{{Name: "app", Kind: KindUnit, Unit: "app", User: true}}, Options{Level: -1})
	require.NoError(t, err)
	assert.Equal(t, []string{"_SYSTEMD_USER_UNIT=app", "_UID=1000", "+", "USER_UNIT=app", "_UID=1000"}, j.queries[2].Matches)
}

func TestRunUnitsWithoutAccessOrSystemd(t *testing.T) {
	src := Source{Name: "nginx", Kind: KindUnit, Unit: "nginx"}
	d := testDeps()
	d.Journal = &fakeJournal{}
	_, _, err := Run(context.Background(), d, []Source{src}, Options{Level: -1})
	assert.Equal(t, apperr.CodePermissionDenied, apperr.CodeOf(err))
	assert.Contains(t, err.Error(), "systemd-journal")

	// The user's own units need no group.
	_, _, err = Run(context.Background(), d, []Source{{Name: "app", Kind: KindUnit, Unit: "app", User: true}}, Options{Level: -1})
	require.NoError(t, err)

	d.JournalReadable = true
	d.Journal = &fakeJournal{err: systemd.ErrUnavailable}
	rep, warnings, err := Run(context.Background(), d, []Source{src}, Options{Level: -1})
	require.NoError(t, err, "no systemd is a warning")
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "nginx skipped")
	assert.NotEmpty(t, rep.Sources[0].Error)
}

// collector gathers what Follow outputs, safely across goroutines.
type collector struct {
	mu    sync.Mutex
	lines []string
	warns []string
}

func (c *collector) output() Output {
	return Output{
		Entry: func(e Entry) { c.mu.Lock(); c.lines = append(c.lines, e.Message); c.mu.Unlock() },
		Warn:  func(w string) { c.mu.Lock(); c.warns = append(c.warns, w); c.mu.Unlock() },
	}
}

func (c *collector) has(n int) func() bool {
	return func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.lines) >= n }
}

func (c *collector) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.lines...)
}

func appendTo(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(data)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// Follow a file through new lines, a partial line, rotation (rename and a
// new file) and truncation, then stop cleanly on cancel.
func TestFollowFileSurvivesRotationAndTruncation(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, dir, "app.log", "old 1\nold 2\n")
	d := testDeps()
	d.Poll = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	var c collector
	done := make(chan error)
	go func() { done <- Follow(ctx, d, []Source{src}, Options{Lines: 1, Level: -1}, c.output()) }()

	wait := func(n int) { require.Eventually(t, c.has(n), time.Second, 2*time.Millisecond, "have %v", c.snapshot()) }
	wait(1) // "old 2": the last line
	appendTo(t, src.Path, "new 1\npart")
	wait(2)
	appendTo(t, src.Path, "ial\n")
	wait(3)

	// Rotation: the old file is renamed, gets one more line, and a new
	// file appears at the path.
	require.NoError(t, os.Rename(src.Path, src.Path+".1"))
	appendTo(t, src.Path+".1", "late line in the old file\n")
	appendTo(t, src.Path, "rotated 1\n")
	wait(5)

	// Truncation: the file is emptied and written again, shorter than
	// before, so it is seen as truncated whenever the next poll runs.
	require.NoError(t, os.Truncate(src.Path, 0))
	appendTo(t, src.Path, "short\n")
	wait(6)

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err, "Ctrl-C is a clean stop")
	case <-time.After(time.Second):
		t.Fatal("Follow did not stop on cancel")
	}
	assert.Equal(t, []string{"old 2", "new 1", "partial", "late line in the old file", "rotated 1", "short"}, c.snapshot())
	assert.Empty(t, c.warns)
}

func TestFollowUnitStreamsJournal(t *testing.T) {
	entries := unitFixture(t)
	raw := strings.Split(strings.TrimSpace(string(testutil.Fixture(t, "systemd/debian-12/journal-unit-json.json"))), "\n")
	var gotCmd platform.Cmd
	stream := func(ctx context.Context, c platform.Cmd, line func([]byte)) error {
		gotCmd = c
		for _, l := range raw { // the last entry shown is sent again: it must be dropped
			line([]byte(l))
		}
		<-ctx.Done()
		return ctx.Err()
	}
	d := testDeps()
	d.Journal, d.JournalReadable, d.Stream = &fakeJournal{entries: entries[:2]}, true, stream

	ctx, cancel := context.WithCancel(context.Background())
	var c collector
	done := make(chan error)
	go func() {
		done <- Follow(ctx, d, []Source{{Name: "twloop", Kind: KindUnit, Unit: "twloop.service"}}, Options{Lines: 10, Level: -1}, c.output())
	}()
	require.Eventually(t, c.has(3), time.Second, 2*time.Millisecond)
	cancel()
	require.NoError(t, <-done)

	assert.Len(t, c.snapshot(), 3, "two from the first read, then only the newer third")
	assert.Equal(t, "journalctl", gotCmd.Name)
	since := fmt.Sprintf("--since=@%d", entries[1].Time.Unix())
	assert.Equal(t, []string{"--no-pager", "--quiet", "--output=json", "--follow", since, "--lines=1000", "--unit=twloop.service"}, gotCmd.Args)
	assert.Contains(t, gotCmd.Env, "LC_ALL=C")
}

func TestFollowFailsFastOnUnreadableSource(t *testing.T) {
	err := Follow(context.Background(), testDeps(), []Source{{Name: "x", Kind: KindFile, Path: filepath.Join(t.TempDir(), "x")}},
		Options{Level: -1}, Output{Entry: func(Entry) {}, Warn: func(string) {}})
	assert.Equal(t, apperr.CodeNotFound, apperr.CodeOf(err))
}
