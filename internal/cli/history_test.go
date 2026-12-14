package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/history"
)

// historyHome isolates HOME, clears the variables that point at other
// history files, and writes the given files under the temp home.
func historyHome(t *testing.T, files map[string]string) string {
	t.Helper()
	cfg := isolate(t)
	home := filepath.Dir(filepath.Dir(filepath.Dir(cfg)))
	for _, k := range []string{"HISTFILE", "ZDOTDIR", "XDG_DATA_HOME", "WAYLAND_DISPLAY", "DISPLAY"} {
		t.Setenv(k, "")
	}
	for rel, content := range files {
		p := filepath.Join(home, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	return home
}

func sampleHistoryResult() historyResult {
	return historyResult{Report: history.Report{
		Query:   "docker",
		Matched: 4,
		Entries: []history.Entry{
			{Command: "docker compose logs -f web", Shell: "zsh", Time: time.Date(2026, 12, 13, 18, 2, 0, 0, time.UTC)},
			{Command: "docker login -u bot -p [redacted] ghcr.io", Shell: "zsh", Time: time.Date(2026, 12, 13, 17, 40, 0, 0, time.UTC), Redacted: true},
			{Command: "for c in $(docker ps -q); do\n  docker restart $c\ndone", Shell: "bash"},
		},
		Sources: []history.Source{
			{Shell: "zsh", Path: "/home/you/.zsh_history", Entries: 812},
			{Shell: "bash", Path: "/home/you/.bash_history", Entries: 120},
		},
	}}
}

func TestRenderHistoryGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderHistory(r, sampleHistoryResult())
	testutil.Golden(t, "history_plain", buf.Bytes())

	var js bytes.Buffer
	require.NoError(t, output.WriteJSON(&js, output.NewEnvelope("history", "dev", sampleHistoryResult(), nil, nil)))
	testutil.Golden(t, "history_json", js.Bytes())
}

func TestHistoryListAndFilter(t *testing.T) {
	historyHome(t, map[string]string{
		".bash_history": "ls\ndocker ps\ngit status\ndocker ps\n",
		".zsh_history":  ": 1700000000:0;docker compose up\n",
	})
	code, out, _ := run(t, "history", "--json")
	require.Equal(t, apperr.ExitOK, code)
	var env struct {
		Data historyResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	var cmds []string
	for _, e := range env.Data.Entries {
		cmds = append(cmds, e.Command)
	}
	assert.Equal(t, []string{"docker compose up", "docker ps", "git status", "ls"}, cmds)
	assert.Len(t, env.Data.Sources, 2)

	code, out, _ = run(t, "history", "docker", "ps", "--plain")
	require.Equal(t, apperr.ExitOK, code)
	assert.Equal(t, "docker ps\ndocker compose up\n", out,
		"not a terminal: the list, one per line; exact matches before fuzzy ones")

	code, out, errOut := run(t, "history", "--limit", "1", "--plain")
	require.Equal(t, apperr.ExitOK, code)
	assert.Equal(t, "docker compose up\n", out)
	assert.Contains(t, errOut, "showing 1 of 4")

	code, out, _ = run(t, "history", "--shell", "bash", "--json")
	require.Equal(t, apperr.ExitOK, code)
	assert.NotContains(t, out, "docker compose up")
}

func TestHistoryRedactsInJSON(t *testing.T) {
	token := "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	historyHome(t, map[string]string{".bash_history": "git push https://" + token + "@github.com/x/y.git\nls\n"})
	code, out, _ := run(t, "history", "--json")
	require.Equal(t, apperr.ExitOK, code)
	assert.NotContains(t, out, token)
	assert.Contains(t, out, "https://[redacted]@github.com/x/y.git")
	assert.Contains(t, out, `"redacted": true`)

	historyFakePicker(t, 1, nil)
	code, out, _ = run(t, "history")
	require.Equal(t, apperr.ExitOK, code)
	assert.Equal(t, "git push https://[redacted]@github.com/x/y.git\n", out, "the picker gives the redacted text")
}

func TestHistoryNoFilesWarns(t *testing.T) {
	historyHome(t, nil)
	code, out, _ := run(t, "history", "--json")
	require.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, "no shell history found")
	assert.Contains(t, out, `"entries": []`)
}

func TestHistoryUsageErrors(t *testing.T) {
	historyHome(t, nil)
	for _, args := range [][]string{{"history", "--limit", "-1"}, {"history", "--shell", "csh"}} {
		code, _, _ := run(t, args...)
		assert.Equal(t, apperr.ExitUsage, code, "%q", args)
	}
}

// historyFakePicker turns the picker on and makes it choose entry i.
func historyFakePicker(t *testing.T, i int, err error) {
	t.Helper()
	oldUse, oldPick := historyUsePicker, historyPick
	historyUsePicker = func(*app) bool { return true }
	historyPick = func(context.Context, io.Reader, io.Writer, history.Report) (int, error) { return i, err }
	t.Cleanup(func() { historyUsePicker, historyPick = oldUse, oldPick })
}

func TestHistoryPickerPrintsOnlyTheChoice(t *testing.T) {
	historyHome(t, map[string]string{".bash_history": "one\ntwo\nthree\n"})
	historyFakePicker(t, 1, nil)
	code, out, _ := run(t, "history")
	require.Equal(t, apperr.ExitOK, code)
	assert.Equal(t, "two\n", out, "stdout holds only the chosen command, for $(tw history)")

	code, out, _ = run(t, "history", "--list")
	require.Equal(t, apperr.ExitOK, code)
	assert.Equal(t, "three\ntwo\none\n", out, "--list never opens the picker")
}

func TestHistoryPickerAbort(t *testing.T) {
	historyHome(t, map[string]string{".bash_history": "one\n"})
	historyFakePicker(t, 0, context.Canceled)
	code, out, _ := run(t, "history")
	assert.Equal(t, apperr.ExitAborted, code)
	assert.Empty(t, out)
}

// historyClipRunner finds a fake clipboard tool, a script in a temp dir.
type historyClipRunner struct {
	platform.ExecRunner
	tools map[string]string
}

func (r historyClipRunner) LookPath(name string) (string, error) {
	if p, ok := r.tools[name]; ok {
		return p, nil
	}
	return (&platformtest.FakeRunner{}).LookPath(name)
}

func TestHistoryCopyFeedsStdin(t *testing.T) {
	historyHome(t, map[string]string{".bash_history": "echo 'secret-free'\nls -la\n"})
	dir := t.TempDir()
	gotStdin, gotArgs := filepath.Join(dir, "stdin"), filepath.Join(dir, "args")
	script := filepath.Join(dir, "wl-copy")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ncat > '"+gotStdin+"'\nprintf '%s' \"$*\" > '"+gotArgs+"'\n"), 0o700))
	t.Setenv("WAYLAND_DISPLAY", "wayland-test")
	runner := historyClipRunner{tools: map[string]string{"wl-copy": script}}

	code, out, _ := runFake(t, platform.OSFS{}, runner, "history", "--copy", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.Contains(t, out, `"copied_with": "wl-copy"`)
	stdin, err := os.ReadFile(gotStdin)
	require.NoError(t, err)
	assert.Equal(t, "ls -la", string(stdin), "the newest entry, on stdin")
	args, err := os.ReadFile(gotArgs)
	require.NoError(t, err)
	assert.Empty(t, string(args), "the text is never an argument")

	// With the picker, the chosen entry is copied and printed.
	historyFakePicker(t, 1, nil)
	code, out, _ = runFake(t, platform.OSFS{}, runner, "history", "--copy")
	require.Equal(t, apperr.ExitOK, code)
	assert.Equal(t, "echo 'secret-free'\n", out)
	stdin, err = os.ReadFile(gotStdin)
	require.NoError(t, err)
	assert.Equal(t, "echo 'secret-free'", string(stdin))
}

func TestHistoryCopyWithoutToolWarns(t *testing.T) {
	historyHome(t, map[string]string{".bash_history": "ls\n"})
	code, out, _ := runFake(t, platform.OSFS{}, &platformtest.FakeRunner{}, "history", "--copy", "--json")
	require.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, "install wl-clipboard")
	assert.NotContains(t, out, "copied_with")
}
