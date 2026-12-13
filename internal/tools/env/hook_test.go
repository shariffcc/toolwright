package env

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
)

// recordingDeps wraps the real FS so tests can prove what was (not) written.
func recordingDeps() (Deps, *platformtest.RecordingFS) {
	rec := &platformtest.RecordingFS{FS: platform.OSFS{}}
	return Deps{FS: rec, Runner: platform.ExecRunner{}}, rec
}

func TestPlanHookInstallDryRunChangesNothing(t *testing.T) {
	dir := newRepo(t)
	d, rec := recordingDeps()

	plan, _, err := PlanHookInstall(context.Background(), d, dir)
	require.NoError(t, err)
	require.NoError(t, plan.Validate())

	// Building the plan is all --dry-run does: nothing may be written.
	assert.Empty(t, rec.Mutations())
	assert.NoFileExists(t, filepath.Join(dir, ".git", "hooks", "pre-commit"))
}

func TestPlanHookInstallWritesHook(t *testing.T) {
	dir := newRepo(t)
	d, _ := recordingDeps()
	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")

	plan, exec, err := PlanHookInstall(context.Background(), d, dir)
	require.NoError(t, err)
	require.Len(t, plan.Runnable(), 1)
	act := plan.Actions[0]
	assert.Equal(t, "env.hook.pre-commit", act.ID)
	assert.Equal(t, confirm.KindWrite, act.Kind)
	assert.Equal(t, hook, act.Target)

	results := confirm.Execute(context.Background(), plan.Runnable(), exec, nil)
	require.Equal(t, confirm.StatusDone, results[0].Status, results[0].Error)

	data, err := os.ReadFile(hook)
	require.NoError(t, err)
	assert.Equal(t, HookScript, string(data))
	info, err := os.Stat(hook)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode().Perm()&0o100, "hook must be executable") // exact bits depend on umask
}

func TestPlanHookInstallRespectsHooksPath(t *testing.T) {
	dir := newRepo(t)
	runGit(t, dir, "config", "core.hooksPath", ".githooks")
	d, _ := recordingDeps()

	plan, exec, err := PlanHookInstall(context.Background(), d, dir)
	require.NoError(t, err)
	hook := filepath.Join(dir, ".githooks", "pre-commit")
	assert.Equal(t, hook, plan.Actions[0].Target)

	results := confirm.Execute(context.Background(), plan.Runnable(), exec, nil)
	require.Equal(t, confirm.StatusDone, results[0].Status, results[0].Error)
	assert.FileExists(t, hook) // the hooks dir was created
}

func TestPlanHookInstallFromSubdir(t *testing.T) {
	dir := newRepo(t)
	runGit(t, dir, "config", "core.hooksPath", ".githooks")
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0o755))
	d, _ := recordingDeps()

	// git answers relative to the directory it runs in ("../.githooks/...").
	plan, _, err := PlanHookInstall(context.Background(), d, filepath.Join(dir, "sub"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, ".githooks", "pre-commit"), plan.Actions[0].Target)
}

func TestPlanHookInstallNeverOverwrites(t *testing.T) {
	dir := newRepo(t)
	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
	mine := "#!/bin/sh\necho mine\n"
	writeFiles(t, filepath.Dir(hook), map[string]string{"pre-commit": mine})
	d, rec := recordingDeps()

	plan, exec, err := PlanHookInstall(context.Background(), d, dir)
	require.NoError(t, err)
	require.NoError(t, plan.Validate())
	require.Len(t, plan.Actions, 1)
	assert.Contains(t, plan.Actions[0].Blocked, "already exists")
	assert.Empty(t, plan.Runnable())

	// Even if a caller ran the blocked action, Execute skips it.
	results := confirm.Execute(context.Background(), plan.Actions, exec, nil)
	assert.Equal(t, confirm.StatusSkipped, results[0].Status)

	assert.Empty(t, rec.Mutations())
	data, err := os.ReadFile(hook)
	require.NoError(t, err)
	assert.Equal(t, mine, string(data))
}

func TestPlanHookInstallRechecksBeforeWriting(t *testing.T) {
	dir := newRepo(t)
	d, rec := recordingDeps()

	plan, exec, err := PlanHookInstall(context.Background(), d, dir)
	require.NoError(t, err)
	require.Len(t, plan.Runnable(), 1)

	// Another tool installs a hook while the user reads the prompt.
	hook := plan.Actions[0].Target
	writeFiles(t, filepath.Dir(hook), map[string]string{"pre-commit": "theirs"})

	err = exec(context.Background(), plan.Actions[0])
	assert.ErrorContains(t, err, "not overwriting")
	assert.Empty(t, rec.Mutations())
	data, _ := os.ReadFile(hook)
	assert.Equal(t, "theirs", string(data))
}

// blindFS loses the race: its Lstat never sees the hook another tool wrote
// after the check.
type blindFS struct{ platform.FS }

func (blindFS) Lstat(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist }

// Even when the existence check misses a hook, the exclusive create refuses
// to overwrite it.
func TestPlanHookInstallExclusiveCreate(t *testing.T) {
	dir := newRepo(t)
	d := Deps{FS: blindFS{platform.OSFS{}}, Runner: platform.ExecRunner{}}
	plan, exec, err := PlanHookInstall(context.Background(), d, dir)
	require.NoError(t, err)
	require.Len(t, plan.Runnable(), 1)

	hook := plan.Actions[0].Target
	writeFiles(t, filepath.Dir(hook), map[string]string{"pre-commit": "theirs"})

	err = exec(context.Background(), plan.Actions[0])
	assert.ErrorContains(t, err, "not overwriting")
	data, _ := os.ReadFile(hook)
	assert.Equal(t, "theirs", string(data))
}

func TestPlanHookInstallNotARepo(t *testing.T) {
	dir := t.TempDir()
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"git": true},
		Responses: map[string]platformtest.Response{
			"git -c core.fsmonitor=false -C " + dir + " rev-parse --git-path hooks/pre-commit": {ExitCode: 128, Stderr: "fatal: not a git repository"},
		},
	}
	_, _, err := PlanHookInstall(context.Background(), Deps{FS: platform.OSFS{}, Runner: runner}, dir)
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
}

// The hook prefers `toolwright` (tw may be another program) and runs the
// check in hook mode on the repository top.
func TestHookScriptPrefersToolwright(t *testing.T) {
	dir := newRepo(t)
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "args")
	fake := func(name string) {
		script := "#!/bin/sh\necho " + name + " \"$@\" > " + log + "\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755)) //nolint:gosec // test helper must be executable
	}
	hook := filepath.Join(t.TempDir(), "pre-commit")
	require.NoError(t, os.WriteFile(hook, []byte(HookScript), 0o755)) //nolint:gosec // hooks must be executable
	// PATH holds only the fakes and git, so an installed toolwright can't
	// leak into the test.
	gitPath, err := exec.LookPath("git")
	require.NoError(t, err)
	require.NoError(t, os.Symlink(gitPath, filepath.Join(bin, "git")))

	runHook := func() string {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", hook)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+bin)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		data, _ := os.ReadFile(log)
		return strings.TrimSpace(string(data))
	}

	fake("tw")
	assert.Equal(t, "tw env --hook --quiet "+dir, runHook())
	fake("toolwright")
	assert.Equal(t, "toolwright env --hook --quiet "+dir, runHook())
}
