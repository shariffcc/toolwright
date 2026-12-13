package env

import (
	"context"
	"os"
	"path/filepath"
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

func TestPlanHookInstallNotARepo(t *testing.T) {
	dir := t.TempDir()
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"git": true},
		Responses: map[string]platformtest.Response{
			"git -C " + dir + " rev-parse --git-path hooks/pre-commit": {ExitCode: 128, Stderr: "fatal: not a git repository"},
		},
	}
	_, _, err := PlanHookInstall(context.Background(), Deps{FS: platform.OSFS{}, Runner: runner}, dir)
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
}
