package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/repos"
)

func TestRenderReposGolden(t *testing.T) {
	r, buf := plainRenderer()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	day := func(n int) *time.Time { t := now.Add(-time.Duration(n) * 24 * time.Hour); return &t }
	renderRepos(r, repos.Report{
		Repos: []repos.Repo{
			{Name: "api", Branch: "main", LastCommit: day(2), Reasons: []string{}},
			{Name: "web", Branch: "feat/login", Dirty: 3, Untracked: 1, Ahead: 2, Unpushed: 2, Stashes: 1, LastCommit: day(40),
				NeedsAttention: true, Reasons: []string{"dirty", "unpushed", "stash"}},
			{Name: "old", Detached: true, Behind: 4, LastCommit: day(400), NeedsAttention: true, Reasons: []string{"detached", "behind"}},
		},
		Counts: repos.Counts{Total: 3, Dirty: 1, NeedsAttention: 2},
	}, false, now)
	testutil.Golden(t, "repos_plain", buf.Bytes())
}

// gitRepo creates a repo with one commit; git's global config is isolated.
func gitRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, kv := range []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"} {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for _, args := range [][]string{
		{"-c", "init.defaultBranch=main", "init", "-q"},
		{"commit", "-q", "--allow-empty", "-m", "init"},
	} {
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
}

func TestReposScanAndPullDryRun(t *testing.T) {
	isolate(t)
	root := t.TempDir()
	gitRepo(t, filepath.Join(root, "clean"))
	// Give "clean" an upstream so it is fully in sync (bare remote outside root).
	remote := filepath.Join(t.TempDir(), "remote.git")
	for _, args := range [][]string{
		{"init", "-q", "--bare", remote},
		{"-C", filepath.Join(root, "clean"), "remote", "add", "origin", remote},
		{"-C", filepath.Join(root, "clean"), "push", "-q", "-u", "origin", "main"},
	} {
		out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	gitRepo(t, filepath.Join(root, "dirty"))
	require.NoError(t, os.WriteFile(filepath.Join(root, "dirty", "new.txt"), []byte("x"), 0o600))

	code, out, _ := run(t, "repos", root, "--dirty", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var env struct {
		Data repos.Report `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.Len(t, env.Data.Repos, 1, "--dirty hides the clean repo")
	assert.Equal(t, "dirty", env.Data.Repos[0].Name)
	assert.Equal(t, 2, env.Data.Counts.Total)

	// "clean" is pullable, "dirty" is blocked; with --dry-run nothing runs.
	code, out, _ = run(t, "repos", "pull", root, "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var pull struct {
		Data confirm.Outcome `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &pull))
	assert.True(t, pull.Data.DryRun)
	assert.Len(t, pull.Data.Plan.Actions, 2)
	assert.Empty(t, pull.Data.Results)
	assert.FileExists(t, filepath.Join(root, "dirty", "new.txt"))
}
