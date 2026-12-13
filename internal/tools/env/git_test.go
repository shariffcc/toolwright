package env

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
)

// isolateGit makes every git process in this test (ours and the ones Check
// starts) ignore the developer's own config: a global excludes file that
// ignores .env* or a global core.hooksPath would change the results.
// t.Setenv also means these tests cannot run in parallel, by design.
func isolateGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	home := t.TempDir()
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL":   "/dev/null",
		"GIT_CONFIG_NOSYSTEM": "1",
		"HOME":                home,
		"XDG_CONFIG_HOME":     home,
		"GIT_AUTHOR_NAME":     "Test",
		"GIT_AUTHOR_EMAIL":    "test@example.com",
		"GIT_COMMITTER_NAME":  "Test",
		"GIT_COMMITTER_EMAIL": "test@example.com",
	} {
		t.Setenv(k, v)
	}
}

// newRepo creates an empty git repository in a temp dir.
func newRepo(t *testing.T) string {
	t.Helper()
	isolateGit(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	return dir
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
}

func realDeps() Deps {
	return Deps{FS: platform.OSFS{}, Runner: platform.ExecRunner{}}
}

// findingsFor returns the findings of one kind for one file.
func findingsFor(r Report, kind Kind, file string) []Finding {
	var out []Finding
	for _, f := range r.Findings {
		if f.Kind == kind && f.File == file {
			out = append(out, f)
		}
	}
	return out
}

// fakeAWSKey is AWS's documented example key, split so that this file
// does not trip the pre-commit secret scan itself.
const fakeAWSKey = "AKIA" + "IOSFODNN7EXAMPLE"

// leakyRepo sets up the scenario the git checks must catch.
func leakyRepo(t *testing.T) string {
	dir := newRepo(t)
	writeFiles(t, dir, map[string]string{
		".gitignore":          ".env\n",
		".env.example":        "A=\n",
		".env":                "A=1\n", // ignored, but force-added: tracked
		".env.local":          "A=2\n", // not ignored, not tracked
		"config.txt":          "# settings\naws = " + fakeAWSKey + "\n",
		"sub/.env.production": "A=3\n",             // staged env file outside dir
		"sub/blob.bin":        fakeAWSKey + "\x00", // binary: not scanned
	})
	runGit(t, dir, "add", ".gitignore", ".env.example", "config.txt", "sub")
	runGit(t, dir, "add", "-f", ".env")
	return dir
}

func TestCheckGitLeaks(t *testing.T) {
	dir := leakyRepo(t)

	r, err := Check(context.Background(), realDeps(), dir)
	require.NoError(t, err)

	// .env: tracked, but .gitignore covers it, so exactly one finding.
	assert.Len(t, findingsFor(r, KindTracked, ".env"), 1)
	assert.Empty(t, findingsFor(r, KindNotIgnored, ".env"))
	assert.Empty(t, findingsFor(r, KindStagedEnv, ".env"), "already reported as tracked")

	// .env.local: not ignored, not tracked.
	assert.Len(t, findingsFor(r, KindNotIgnored, ".env.local"), 1)
	assert.Empty(t, findingsFor(r, KindTracked, ".env.local"))

	// Templates are meant to be committed.
	assert.Empty(t, findingsFor(r, KindNotIgnored, ".env.example"))
	assert.Empty(t, findingsFor(r, KindStagedEnv, ".env.example"))

	// Staged secret, redacted.
	secrets := findingsFor(r, KindSecret, "config.txt")
	require.Len(t, secrets, 1)
	assert.Equal(t, 2, secrets[0].Line)
	assert.Contains(t, secrets[0].Message, "AWS access key ID")
	assert.Contains(t, secrets[0].Message, "AKIA…")
	assert.NotContains(t, secrets[0].Message, fakeAWSKey)
	assert.NotContains(t, secrets[0].Fix, fakeAWSKey)
	assert.Empty(t, findingsFor(r, KindSecret, "sub/blob.bin"), "binary files are skipped")

	// Staged env file elsewhere in the repo.
	assert.Len(t, findingsFor(r, KindStagedEnv, "sub/.env.production"), 1)

	assert.True(t, r.Failed())
}

func TestCheckGitFromSubdir(t *testing.T) {
	dir := leakyRepo(t)

	r, err := Check(context.Background(), realDeps(), filepath.Join(dir, "sub"))
	require.NoError(t, err)

	// File paths are relative to the checked directory.
	assert.Len(t, findingsFor(r, KindSecret, "../config.txt"), 1)
	// Inside dir, a staged env file is reported once, as tracked.
	assert.Len(t, findingsFor(r, KindTracked, ".env.production"), 1)
	assert.Empty(t, findingsFor(r, KindStagedEnv, ".env.production"))
	assert.Len(t, findingsFor(r, KindNotIgnored, ".env.production"), 1)
}

func TestCheckGitClean(t *testing.T) {
	dir := newRepo(t)
	writeFiles(t, dir, map[string]string{
		".gitignore":   ".env*\n!.env.example\n",
		".env.example": "A=\n",
		".env":         "A=1\n",
	})
	runGit(t, dir, "add", ".")

	r, err := Check(context.Background(), realDeps(), dir)
	require.NoError(t, err)
	assert.False(t, r.Failed(), "findings: %+v", r.Findings)
}

func TestCheckRealNotARepo(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	// Stop git from walking up into some repo that contains the temp dir.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("A=1\n"), 0o600))

	r, err := Check(context.Background(), realDeps(), dir)
	require.NoError(t, err)
	assert.Len(t, findingsFor(r, KindNotGitRepo, ""), 1)
	assert.False(t, r.Failed())
}

// In the pre-commit hook only leaks block: the secret, the tracked .env and
// the staged .env.production. The missing ignore rule for .env.local is a
// warning.
func TestForHookBlocksOnlyLeaks(t *testing.T) {
	dir := leakyRepo(t)
	r, err := Check(context.Background(), realDeps(), dir)
	require.NoError(t, err)

	h := r.ForHook()
	assert.Equal(t, 3, h.Problems)
	for _, f := range h.Findings {
		if f.Severity == SeverityProblem {
			assert.Contains(t, []Kind{KindSecret, KindTracked, KindStagedEnv}, f.Kind, f.Message)
		}
	}
	require.Len(t, findingsFor(h, KindNotIgnored, ".env.local"), 1)
	assert.Equal(t, SeverityWarning, findingsFor(h, KindNotIgnored, ".env.local")[0].Severity)
	assert.Equal(t, SeverityProblem, findingsFor(r, KindNotIgnored, ".env.local")[0].Severity, "ForHook does not change the original")
}

// .env/.env.example drift never blocks a commit.
func TestForHookDriftIsAWarning(t *testing.T) {
	dir := newRepo(t)
	writeFiles(t, dir, map[string]string{
		".gitignore":   ".env\n",
		".env.example": "A=\nB=\nC=\n",
		".env":         "A=1\nB=\nA=2\n", // C missing, B empty, A duplicated
	})
	r, err := Check(context.Background(), realDeps(), dir)
	require.NoError(t, err)
	require.True(t, r.Failed(), "plain tw env still fails on drift (CI contract)")

	h := r.ForHook()
	assert.False(t, h.Failed())
	assert.Len(t, findingsFor(h, KindMissingKey, ".env"), 1)
	for _, f := range h.Findings {
		assert.NotEqual(t, SeverityProblem, f.Severity, f.Message)
	}
}

// See repos.TestScanNeverRunsRepoFSMonitor: a repo-local core.fsmonitor
// program must never run when tw env inspects the repo.
func TestCheckNeverRunsRepoFSMonitor(t *testing.T) {
	dir := newRepo(t)
	writeFiles(t, dir, map[string]string{"a.txt": "a", ".env": "A=1\n"})
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-qm", "a")

	marker := filepath.Join(t.TempDir(), "ran")
	hook := filepath.Join(t.TempDir(), "fsmonitor.sh")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700)) //nolint:gosec // test hook must be executable
	runGit(t, dir, "config", "core.fsmonitor", hook)

	runGit(t, dir, "status", "--porcelain") // plain git runs it: the test can fail
	require.FileExists(t, marker)
	require.NoError(t, os.Remove(marker))

	_, err := Check(context.Background(), realDeps(), dir)
	require.NoError(t, err)
	assert.NoFileExists(t, marker)
}
