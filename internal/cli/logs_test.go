package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/logs"
)

func logsSampleReport() logs.Report {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 13, h, m, 0, 0, time.UTC) }
	return logs.Report{
		Sources: []logs.Source{
			{Name: "app.log", Kind: logs.KindFile, Path: "/srv/app/app.log", Lines: 3},
			{Name: "nginx", Kind: logs.KindUnit, Unit: "nginx", Lines: 2},
		},
		Entries: []logs.Entry{
			{Time: at(9, 0), Source: "app.log", Message: "2026-12-13T09:00:00Z started on :8080"},
			{Time: at(9, 1), Source: "nginx", Level: "info", Message: "Started nginx.service - A high performance web server."},
			{Time: at(9, 5), Source: "app.log", Level: "err", Message: "2026-12-13T09:05:00Z level=error msg=\"db timeout\""},
			{Source: "app.log", Message: "    at db.Query (db.go:42)"},
			{Time: at(9, 6), Source: "nginx", Level: "warning", Message: "upstream timed out (110: Connection timed out)"},
		},
	}
}

func TestRenderLogsGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderLogs(r, logsSampleReport(), time.UTC)
	testutil.Golden(t, "logs_plain", buf.Bytes())

	var js bytes.Buffer
	require.NoError(t, output.WriteJSON(&js, output.NewEnvelope("logs", "dev", logsSampleReport(), nil, nil)))
	testutil.Golden(t, "logs_json", js.Bytes())
}

// logsReadable makes the system journal readable (or not) for one test.
func logsReadable(t *testing.T, ok bool) {
	t.Helper()
	old := logsJournalReadable
	logsJournalReadable = func() bool { return ok }
	t.Cleanup(func() { logsJournalReadable = old })
}

func logsWrite(t *testing.T, dir, name, data string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, []byte(data), 0o600))
	return p
}

type logsEnvelope struct {
	OK       bool        `json:"ok"`
	Data     logs.Report `json:"data"`
	Warnings []string    `json:"warnings"`
	Error    *struct {
		Code    apperr.Code `json:"code"`
		Message string      `json:"message"`
	} `json:"error"`
}

func TestLogsFilesJSON(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	a := logsWrite(t, dir, "a.log", "2026-12-13T10:00:00Z a1\n2026-12-13T12:00:00Z a2\n")
	b := logsWrite(t, dir, "b.log", "2026-12-13T11:00:00Z b1\n")
	code, out, _ := runFake(t, platform.OSFS{}, &platformtest.FakeRunner{}, "logs", "--json", "-n", "5", a, b)
	require.Equal(t, apperr.ExitOK, code, out)
	var env logsEnvelope
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.True(t, env.OK)
	var got []string
	for _, e := range env.Data.Entries {
		got = append(got, e.Source+" "+e.Message)
	}
	assert.Equal(t, []string{"a.log 2026-12-13T10:00:00Z a1", "b.log 2026-12-13T11:00:00Z b1", "a.log 2026-12-13T12:00:00Z a2"}, got)
	assert.Equal(t, "file", env.Data.Sources[0].Kind)
}

func TestLogsMissingFileIsNotFound(t *testing.T) {
	isolate(t)
	ok := logsWrite(t, t.TempDir(), "ok.log", "fine\n")
	code, out, stderr := runFake(t, platform.OSFS{}, &platformtest.FakeRunner{}, "logs", "--plain", ok, "/nonexistent/x.log")
	assert.Equal(t, apperr.ExitError, code)
	assert.Contains(t, out, "ok.log | fine", "readable sources are still shown")
	assert.Contains(t, stderr, "no such file: /nonexistent/x.log")
}

const logsUnitCmd = "journalctl --no-pager --quiet --output=json --unit=twloop --lines=50"

func logsUnitRunner(t *testing.T) *platformtest.FakeRunner {
	return &platformtest.FakeRunner{
		Installed: map[string]bool{"journalctl": true},
		Responses: map[string]platformtest.Response{
			logsUnitCmd: {Stdout: string(testutil.Fixture(t, "systemd/debian-12/journal-unit-json.json"))},
		},
	}
}

func TestLogsUnitFromJournal(t *testing.T) {
	isolate(t)
	logsReadable(t, true)
	runner := logsUnitRunner(t)
	code, out, _ := runFake(t, testutil.BootedFS(t), runner, "logs", "--plain", "twloop")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.Equal(t, []string{logsUnitCmd}, runner.Calls())
	assert.Contains(t, out, "twloop | ")
	assert.Contains(t, out, "twloop.service: Failed with result 'exit-code'.")
	assert.Equal(t, "LC_ALL=C", runner.Cmds()[0].Env[0])
}

func TestLogsUnreadableJournalIsPermissionDenied(t *testing.T) {
	isolate(t)
	logsReadable(t, false)
	code, _, stderr := runFake(t, testutil.BootedFS(t), logsUnitRunner(t), "logs", "unit:twloop")
	assert.Equal(t, apperr.ExitPermissionDenied, code)
	assert.Contains(t, stderr, "systemd-journal")
}

func TestLogsWithoutSystemdWarnsAndExits0(t *testing.T) {
	isolate(t)
	logsReadable(t, true)
	code, _, stderr := runFake(t, platform.OSFS{Root: t.TempDir()}, &platformtest.FakeRunner{}, "logs", "unit:nginx")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, stderr, "nginx skipped: systemd is not running")
}

func TestLogsUsageErrors(t *testing.T) {
	isolate(t)
	for _, args := range [][]string{
		{"logs"},
		{"logs", "-n", "0", "nginx"},
		{"logs", "--grep", "(", "nginx"},
		{"logs", "--since", "soon", "nginx"},
		{"logs", "--level", "loud", "nginx"},
		{"logs", "unit:ssh*"},
		{"logs", t.TempDir()},
	} {
		code, _, _ := runFake(t, testutil.BootedFS(t), &platformtest.FakeRunner{}, args...)
		assert.Equal(t, apperr.ExitUsage, code, "%v", args)
	}
}

// logsSyncBuffer is a bytes.Buffer safe to read while a follow writes it.
type logsSyncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logsSyncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logsSyncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// logsStreamFake is a fake runner that can also stream (journalctl -f).
type logsStreamFake struct {
	*platformtest.FakeRunner
	lines []string
	mu    sync.Mutex
	cmd   platform.Cmd
}

func (f *logsStreamFake) Stream(ctx context.Context, c platform.Cmd, line func([]byte)) error {
	f.mu.Lock()
	f.cmd = c
	f.mu.Unlock()
	for _, l := range f.lines {
		line([]byte(l))
	}
	<-ctx.Done()
	return ctx.Err()
}

// runLogsFollow runs `tw logs -f ...` until stdout has want lines, then
// cancels it like Ctrl-C would.
func runLogsFollow(t *testing.T, fsys platform.FS, runner platform.Runner, want int, during func(), args ...string) (int, []string) {
	t.Helper()
	var out, errOut logsSyncBuffer
	a := &app{
		stdin: strings.NewReader(""), stdout: &out, stderr: &errOut,
		tool: "tw", log: slog.New(slog.DiscardHandler),
		fs: fsys, runner: runner, getenv: os.Getenv,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int)
	go func() { done <- execute(ctx, a, args) }()
	lines := func() []string { return strings.Split(strings.TrimRight(out.String(), "\n"), "\n") }
	if during != nil {
		require.Eventually(t, func() bool { return strings.Count(out.String(), "\n") >= 1 }, 2*time.Second, 5*time.Millisecond, errOut.String())
		during()
	}
	require.Eventually(t, func() bool { return strings.Count(out.String(), "\n") >= want }, 2*time.Second, 5*time.Millisecond,
		"stdout %q stderr %q", out.String(), errOut.String())
	cancel()
	select {
	case code := <-done:
		return code, lines()
	case <-time.After(2 * time.Second):
		t.Fatal("tw logs -f did not stop on cancel")
		return 0, nil
	}
}

func TestLogsFollowJSONIsNDJSON(t *testing.T) {
	isolate(t)
	logsReadable(t, true)
	file := logsWrite(t, t.TempDir(), "app.log", "first\n")
	raw := strings.Split(strings.TrimSpace(string(testutil.Fixture(t, "systemd/debian-12/journal-unit-json.json"))), "\n")
	runner := &logsStreamFake{FakeRunner: &platformtest.FakeRunner{
		Installed: map[string]bool{"journalctl": true},
		Responses: map[string]platformtest.Response{"journalctl --no-pager --quiet --output=json --unit=twloop --lines=1": {}},
	}, lines: raw}

	code, lines := runLogsFollow(t, testutil.BootedFS(t), runner, 5, func() {
		f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
		require.NoError(t, err)
		_, err = f.WriteString("second\n")
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}, "logs", "--json", "-f", "-n", "1", file, "twloop")
	assert.Equal(t, apperr.ExitOK, code, "Ctrl-C ends a follow normally")

	var msgs []string
	for _, l := range lines {
		var e logs.Entry
		require.NoError(t, json.Unmarshal([]byte(l), &e), "every line is one JSON object: %q", l)
		msgs = append(msgs, e.Source+" "+e.Message)
	}
	assert.Contains(t, msgs, "app.log first")
	assert.Contains(t, msgs, "app.log second")
	assert.Contains(t, msgs, "twloop twloop.service: Failed with result 'exit-code'.")
	assert.Equal(t, []string{"--no-pager", "--quiet", "--output=json", "--follow", "--lines=0", "--unit=twloop"}, runner.cmd.Args,
		"nothing shown from the journal yet: only new entries")
}

func TestLogsExecStream(t *testing.T) {
	var got []string
	err := logsExecStream(context.Background(), platform.Cmd{Name: "printf", Args: []string{"a\\nb\\n"}}, func(b []byte) { got = append(got, string(b)) })
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, got)

	// A line longer than the scanner allows: head then blocks writing to a
	// pipe nobody reads, so without the kill Wait would never return.
	start := time.Now()
	err = logsExecStream(context.Background(), platform.Cmd{Name: "head", Args: []string{"-c", "20000000", "/dev/zero"}}, func([]byte) {})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading head output")
	assert.Less(t, time.Since(start), 5*time.Second)
}
