package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/saved"
)

// savedIsolate isolates HOME and returns where commands.toml goes.
func savedIsolate(t *testing.T) string {
	t.Helper()
	cfg := isolate(t)
	return filepath.Join(filepath.Dir(cfg), saved.FileName)
}

// savedFixedClock makes created/updated times predictable.
func savedFixedClock(t *testing.T) {
	t.Helper()
	old := savedNow
	savedNow = func() time.Time { return time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC) }
	t.Cleanup(func() { savedNow = old })
}

func mustSave(t *testing.T, args ...string) {
	t.Helper()
	code, out, errOut := run(t, append([]string{"save"}, args...)...)
	require.Equal(t, apperr.ExitOK, code, out+errOut)
}

// savedExec runs the command tree like execute() does but returns cobra's
// error, so tests can see the runExitError before root.go maps it.
func savedExec(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	a := &app{
		stdin: strings.NewReader(""), stdout: &out, stderr: &errOut,
		tool: "tw", log: slog.New(slog.DiscardHandler),
		fs: platform.OSFS{}, runner: platform.ExecRunner{}, getenv: os.Getenv,
	}
	root := newRootCmd(a)
	root.SetArgs(args)
	root.SetIn(a.stdin)
	root.SetOut(a.stdout)
	root.SetErr(a.stderr)
	err = root.ExecuteContext(context.Background())
	return out.String(), errOut.String(), err
}

func sampleSavedReport() savedReport {
	when := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	return savedReport{
		Path: "/home/you/.config/toolwright/commands.toml",
		Commands: []savedCommand{
			{
				Entry:  saved.Entry{Name: "deploy", Command: `ssh {host} 'cd app && git pull'`, Description: "pull the app on a host", Created: when, Updated: when},
				Params: []saved.Param{{Name: "host"}},
			},
			{
				Entry:  saved.Entry{Name: "logs", Command: "journalctl -u {unit:nginx} -n {lines:50}", Created: when, Updated: when},
				Params: []saved.Param{{Name: "unit", Default: "nginx", HasDefault: true}, {Name: "lines", Default: "50", HasDefault: true}},
			},
			{
				Entry:  saved.Entry{Name: "up", Command: "docker compose pull\ndocker compose up -d", Created: when, Updated: when},
				Params: []saved.Param{},
			},
		},
	}
}

func TestRenderSavedGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderSaved(r, sampleSavedReport())
	testutil.Golden(t, "saved_plain", buf.Bytes())

	var js bytes.Buffer
	require.NoError(t, output.WriteJSON(&js, output.NewEnvelope("saved", "dev", sampleSavedReport(), nil, nil)))
	testutil.Golden(t, "saved_json", js.Bytes())
}

func TestSaveListRunRemove(t *testing.T) {
	path := savedIsolate(t)
	savedFixedClock(t)

	code, _, errOut := run(t, "save", "greet", `printf 'hello %s\n' {who:world}`, "--description", "say hello")
	require.Equal(t, apperr.ExitOK, code, errOut)
	assert.Contains(t, errOut, "tw run greet [who=...]")

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "commands.toml is private")

	code, out, _ := run(t, "saved", "--json")
	require.Equal(t, apperr.ExitOK, code)
	var env struct {
		Data savedReport `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, path, env.Data.Path)
	require.Len(t, env.Data.Commands, 1)
	assert.Equal(t, "say hello", env.Data.Commands[0].Description)
	assert.Equal(t, []saved.Param{{Name: "who", Default: "world", HasDefault: true}}, env.Data.Commands[0].Params)

	code, out, errOut = run(t, "run", "greet", "who=you & me")
	require.Equal(t, apperr.ExitOK, code, errOut)
	assert.Equal(t, "hello you & me\n", out)
	assert.Contains(t, errOut, `$ printf 'hello %s\n' 'you & me'`, "the resolved command goes to stderr")

	code, out, _ = run(t, "run", "greet")
	require.Equal(t, apperr.ExitOK, code)
	assert.Equal(t, "hello world\n", out, "the default")

	code, _, _ = run(t, "saved", "rm", "greet", "--yes")
	require.Equal(t, apperr.ExitOK, code)
	code, out, _ = run(t, "saved", "--json")
	require.Equal(t, apperr.ExitOK, code)
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Empty(t, env.Data.Commands)
}

func TestSaveRefusesSingleQuotedPlaceholder(t *testing.T) {
	path := savedIsolate(t)
	code, out, _ := run(t, "save", "deploy", "ssh {host} 'cd {dir} && git pull'", "--json")
	assert.Equal(t, apperr.ExitUsage, code)
	assert.Contains(t, out, "{dir} is inside single quotes")
	assert.NoFileExists(t, path)
}

func TestSaveUsageErrors(t *testing.T) {
	savedIsolate(t)
	for _, args := range [][]string{
		{"save", "bad name", "ls"},
		{"save", "x.y", "ls"},
		{"save", "x", "  "},
		{"save", "x"},
		{"save", "x", "echo `id {u}`"},
	} {
		code, _, _ := run(t, args...)
		assert.Equal(t, apperr.ExitUsage, code, "%q", args)
	}
}

// savedFileState is what a --dry-run must leave untouched.
type savedFileState struct {
	data []byte
	info os.FileInfo
}

func savedState(t *testing.T, path string) savedFileState {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	return savedFileState{data: data, info: info}
}

func assertSavedUnchanged(t *testing.T, path string, before savedFileState) {
	t.Helper()
	after := savedState(t, path)
	assert.Equal(t, string(before.data), string(after.data))
	assert.Equal(t, before.info.ModTime(), after.info.ModTime())
	assert.True(t, os.SameFile(before.info, after.info), "same inode: the file was not replaced")
}

func TestSaveReplaceGoesThroughConfirm(t *testing.T) {
	path := savedIsolate(t)
	mustSave(t, "deploy", "echo old {x}")
	before := savedState(t, path)

	// --dry-run shows the plan with old → new and changes nothing.
	code, out, _ := run(t, "save", "deploy", "echo new {x}", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var env struct {
		Data confirm.Outcome `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.Len(t, env.Data.Plan.Actions, 1)
	act := env.Data.Plan.Actions[0]
	assert.Equal(t, "save.replace.deploy", act.ID)
	assert.Equal(t, confirm.KindWrite, act.Kind)
	assert.Contains(t, act.Description, "echo old {x} → echo new {x}")
	assertSavedUnchanged(t, path, before)

	// Without --yes and without a terminal: refused, nothing changed.
	code, _, _ = run(t, "save", "deploy", "echo new {x}")
	assert.Equal(t, apperr.ExitAborted, code)
	assertSavedUnchanged(t, path, before)

	code, _, _ = run(t, "save", "deploy", "echo new {x}", "--yes")
	require.Equal(t, apperr.ExitOK, code)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "echo new {x}")
	assert.NotContains(t, string(data), "echo old")
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestSaveNewNameDryRunWritesNothing(t *testing.T) {
	path := savedIsolate(t)
	code, out, _ := run(t, "save", "x", "ls", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, `"dry_run": true`)
	assert.NoFileExists(t, path)
}

func TestSaveSameCommandIsUnchanged(t *testing.T) {
	path := savedIsolate(t)
	mustSave(t, "x", "ls")
	before := savedState(t, path)
	code, out, _ := run(t, "save", "x", "ls", "--json")
	require.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, `"unchanged": true`)
	assertSavedUnchanged(t, path, before)
}

func TestSavedRmGoesThroughConfirm(t *testing.T) {
	path := savedIsolate(t)
	mustSave(t, "a", "echo a")
	mustSave(t, "b", "echo b")
	before := savedState(t, path)

	code, out, _ := run(t, "saved", "rm", "a", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code)
	var env struct {
		Data confirm.Outcome `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.Len(t, env.Data.Plan.Actions, 1)
	assert.Equal(t, "saved.rm.a", env.Data.Plan.Actions[0].ID)
	assert.Equal(t, confirm.KindDelete, env.Data.Plan.Actions[0].Kind)
	assertSavedUnchanged(t, path, before)

	code, _, _ = run(t, "saved", "rm", "a")
	assert.Equal(t, apperr.ExitAborted, code, "no terminal, no --yes")
	assertSavedUnchanged(t, path, before)

	code, _, _ = run(t, "saved", "rm", "nope", "--yes")
	assert.Equal(t, apperr.ExitError, code, "not_found")

	code, _, _ = run(t, "saved", "rm", "a", "--yes")
	require.Equal(t, apperr.ExitOK, code)
	_, out, _ = run(t, "saved", "--json")
	assert.NotContains(t, out, `"name": "a"`)
	assert.Contains(t, out, `"name": "b"`)
}

// TestRunInjectionThroughCLI runs PLAN §5.6's value through the whole
// command: it must arrive as one literal argument and run nothing.
func TestRunInjectionThroughCLI(t *testing.T) {
	savedIsolate(t)
	dir := t.TempDir()
	pwned := filepath.Join(dir, "pwned")
	out := filepath.Join(dir, "out")
	mustSave(t, "echo-to", `printf '%s' {v} > {file}`)

	nasty := "'; touch " + pwned + "; '"
	code, _, errOut := run(t, "run", "echo-to", "v="+nasty, "file="+out)
	require.Equal(t, apperr.ExitOK, code, errOut)
	got, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, nasty, string(got))
	assert.NoFileExists(t, pwned)
}

// TestRunValueInsideFunction is the reported case: in a shell function $1
// is the function's argument, so the value must not be read from $1 there.
func TestRunValueInsideFunction(t *testing.T) {
	savedIsolate(t)
	mustSave(t, "c", `f() { printf '[%s]' {dir}/cache; }; f`)
	code, out, errOut := run(t, "run", "c", "dir=/tmp/x")
	require.Equal(t, apperr.ExitOK, code, errOut)
	assert.Equal(t, "[/tmp/x/cache]", out)
}

func TestRunDryRunOnlyPrints(t *testing.T) {
	savedIsolate(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	mustSave(t, "touch-it", "touch {file} && echo {msg:done}")

	code, out, errOut := run(t, "run", "touch-it", "file=/tmp/x y/ran", "--dry-run", "--plain")
	require.Equal(t, apperr.ExitOK, code, errOut)
	testutil.Golden(t, "run_dryrun_plain", []byte(out))
	assert.Contains(t, errOut, "dry run")

	code, out, _ = run(t, "run", "touch-it", "file="+marker, "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code)
	assert.NoFileExists(t, marker)
	assert.NotContains(t, out, "exit_code", "nothing ran, so there is no status")
}

func TestRunJSONCapturesOutput(t *testing.T) {
	savedIsolate(t)
	mustSave(t, "both", `printf 'out %s\n' {who}; echo err >&2`)
	code, out, _ := run(t, "run", "both", "who=a b", "--json")
	require.Equal(t, apperr.ExitOK, code)
	testutil.Golden(t, "run_json", []byte(out))
}

func TestRunUsageErrors(t *testing.T) {
	savedIsolate(t)
	mustSave(t, "deploy", "echo {host} {dir:app}")

	code, _, errOut := run(t, "run", "deploy")
	assert.Equal(t, apperr.ExitUsage, code)
	assert.Contains(t, errOut, "missing value(s): host=...")
	assert.Contains(t, errOut, "tw run deploy host=... [dir=...]")

	for _, args := range [][]string{
		{"run", "deploy", "host=a", "nope=1"},
		{"run", "deploy", "host"},
		{"run", "deploy", "host=a", "host=b"},
		{"run"},
	} {
		code, _, _ := run(t, args...)
		assert.Equal(t, apperr.ExitUsage, code, "%q", args)
	}

	code, _, _ = run(t, "run", "missing")
	assert.Equal(t, apperr.ExitError, code, "not_found")
}

// TestRunHandEditedTemplateIsCheckedAgain: commands.toml can be edited by
// hand, so tw run applies the single-quote rule again.
func TestRunHandEditedTemplateIsCheckedAgain(t *testing.T) {
	path := savedIsolate(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("[commands.bad]\ncommand = \"echo '{x}'\"\n"), 0o600))
	code, _, errOut := run(t, "run", "bad", "x=1")
	assert.Equal(t, apperr.ExitUsage, code)
	assert.Contains(t, errOut, "inside single quotes")
}

func TestRunExitStatusPropagates(t *testing.T) {
	savedIsolate(t)
	mustSave(t, "fail", "echo failing >&2; exit {code}")

	_, errOut, err := savedExec(t, "run", "fail", "code=7")
	got, ok := runExitStatus(err)
	require.True(t, ok, "tw run returns a runExitError: %v", err)
	assert.Equal(t, 7, got)
	assert.Contains(t, errOut, "failing")

	// --json: the envelope is ok (tw ran the command) and has exit_code.
	out, _, err := savedExec(t, "run", "fail", "code=42", "--json")
	got, ok = runExitStatus(err)
	require.True(t, ok)
	assert.Equal(t, 42, got)
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			ExitCode int    `json:"exit_code"`
			Stderr   string `json:"stderr"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.True(t, env.OK)
	assert.Equal(t, 42, env.Data.ExitCode)
	assert.Equal(t, "failing\n", env.Data.Stderr)

	_, _, err = savedExec(t, "run", "fail", "code=0")
	assert.NoError(t, err)
	_, ok = runExitStatus(apperr.Usage("x"))
	assert.False(t, ok)
}

// TestRunExitStatusThroughExecute checks the process exit code. It needs
// the root.go change described at runExitStatus.
func TestRunExitStatusThroughExecute(t *testing.T) {
	savedIsolate(t)
	mustSave(t, "fail", "exit {code}")
	code, out, errOut := run(t, "run", "fail", "code=7")
	assert.Equal(t, 7, code)
	assert.Empty(t, out)
	assert.NotContains(t, errOut, "tw:", "no error line: the command already reported its failure")
	code, _, _ = run(t, "run", "fail", "code=9", "--json")
	assert.Equal(t, 9, code)
}

func TestRunRecordsAudit(t *testing.T) {
	cfg := isolate(t)
	mustSave(t, "ok", "true {secret:x}")
	code, _, _ := run(t, "run", "ok", "secret=hunter2")
	require.Equal(t, apperr.ExitOK, code)
	logPath := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(cfg))), ".local", "state", "toolwright", "audit.jsonl")
	data, err := os.ReadFile(logPath)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"action":"run.exec.ok"`)
	assert.NotContains(t, string(data), "hunter2", "values are never logged")
}

// TestSavedHistoryNeverInMCP: PLAN §5.7 never exposes save, run, saved or
// history.
func TestSavedHistoryNeverInMCP(t *testing.T) {
	isolate(t)
	_, cs := connect(t, setupApp(t), false)
	names := toolNames(t, cs)
	for _, forbidden := range []string{"save", "run", "saved", "history"} {
		assert.NotContains(t, names, forbidden)
	}
}
