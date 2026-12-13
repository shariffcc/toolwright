package env

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
)

// writeFiles creates name -> content files in dir.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
}

// noGitDeps uses the real filesystem but a runner without git, so only the
// file comparison runs.
func noGitDeps() Deps {
	return Deps{FS: platform.OSFS{}, Runner: &platformtest.FakeRunner{}}
}

// brief drops the human text so tests compare the facts.
type brief struct {
	Kind     Kind
	Severity Severity
	File     string
	Line     int
	Key      string
}

func briefs(fs []Finding) []brief {
	out := make([]brief, 0, len(fs))
	for _, f := range fs {
		out = append(out, brief{f.Kind, f.Severity, f.File, f.Line, f.Key})
	}
	return out
}

func TestCheckCompare(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		".env.example": "A=\nB=x\nC=\n",
		".env.sample":  "OTHER=1\n", // second template: ignored for comparison
		".env":         "A=1\nB=\nD=4\n",
		".env.local":   "A=2\nB=2\nC=3\n",
		".env.bak":     "junk",
		".env~":        "junk",
		".envrc":       "use flake",
		"main.go":      "package main",
	})
	require.NoError(t, os.Mkdir(filepath.Join(dir, ".env.d"), 0o755))

	r, err := Check(context.Background(), noGitDeps(), dir)
	require.NoError(t, err)

	assert.Equal(t, dir, r.Dir)
	assert.Equal(t, ".env.example", r.Template)
	assert.Equal(t, []FileInfo{
		{".env", RoleEnv, 3},
		{".env.example", RoleTemplate, 3},
		{".env.local", RoleEnv, 3},
		{".env.sample", RoleTemplate, 1},
	}, r.Files)
	assert.Equal(t, []brief{
		{KindNotGitRepo, SeverityInfo, "", 0, ""},
		{KindMissingKey, SeverityProblem, ".env", 0, "C"},
		{KindEmptyValue, SeverityProblem, ".env", 2, "B"},
		{KindExtraKey, SeverityInfo, ".env", 3, "D"},
	}, briefs(r.Findings))
	assert.Equal(t, 2, r.Problems)
	assert.True(t, r.Failed())
}

func TestCheckParseProblems(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".env": "A=1\nnot an assignment\nA=2\n"})

	r, err := Check(context.Background(), noGitDeps(), dir)
	require.NoError(t, err)
	assert.Empty(t, r.Template)
	assert.Equal(t, []brief{
		{KindNotGitRepo, SeverityInfo, "", 0, ""},
		{KindParseError, SeverityProblem, ".env", 2, ""},
		{KindDuplicateKey, SeverityProblem, ".env", 3, "A"},
	}, briefs(r.Findings))
	assert.Equal(t, 2, r.Problems)
}

func TestCheckTemplateWithoutEnvIsFine(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".env.example": "A=\n"})

	r, err := Check(context.Background(), noGitDeps(), dir)
	require.NoError(t, err)
	assert.False(t, r.Failed())
	assert.Equal(t, []brief{
		{KindNoEnvFile, SeverityInfo, "", 0, ""},
		{KindNotGitRepo, SeverityInfo, "", 0, ""},
	}, briefs(r.Findings))
	assert.Equal(t, "cp .env.example .env", r.Findings[0].Fix)
}

func TestCheckEmptyDir(t *testing.T) {
	r, err := Check(context.Background(), noGitDeps(), t.TempDir())
	require.NoError(t, err)
	assert.False(t, r.Failed())
	assert.NotNil(t, r.Files, "JSON should show [] not null")
	assert.Equal(t, KindNoEnvFile, r.Findings[0].Kind)
}

func TestCheckBadDir(t *testing.T) {
	dir := t.TempDir()
	_, err := Check(context.Background(), noGitDeps(), filepath.Join(dir, "missing"))
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))

	writeFiles(t, dir, map[string]string{"file": "x"})
	_, err = Check(context.Background(), noGitDeps(), filepath.Join(dir, "file"))
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
}

func TestCheckNotARepo(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".env": "A=1\n"})
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"git": true},
		Responses: map[string]platformtest.Response{
			"git -c core.fsmonitor=false -C " + dir + " rev-parse --show-toplevel --show-prefix": {
				ExitCode: 128, Stderr: "fatal: not a git repository (or any of the parent directories): .git\n",
			},
		},
	}
	r, err := Check(context.Background(), Deps{FS: platform.OSFS{}, Runner: runner}, dir)
	require.NoError(t, err)
	require.Len(t, r.Findings, 1)
	assert.Equal(t, KindNotGitRepo, r.Findings[0].Kind)
	assert.Contains(t, r.Findings[0].Message, "not a git repository")
	assert.False(t, r.Failed())
}

func TestCheckGitFailureIsAnError(t *testing.T) {
	// check-ignore exit 128 is git breaking, not "file is not ignored".
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".env": "A=1\n"})
	git := "git -c core.fsmonitor=false -C " + dir + " "
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"git": true},
		Responses: map[string]platformtest.Response{
			git + "rev-parse --show-toplevel --show-prefix": {Stdout: dir + "\n\n"},
			git + "ls-files --error-unmatch -- .env":        {ExitCode: 1},
			git + "check-ignore -q --no-index -- .env":      {ExitCode: 128, Stderr: "fatal: boom"},
		},
	}
	_, err := Check(context.Background(), Deps{FS: platform.OSFS{}, Runner: runner}, dir)
	assert.ErrorContains(t, err, "check-ignore")
}

func TestRelToDir(t *testing.T) {
	assert.Equal(t, "a/b.txt", relToDir("", "a/b.txt"))
	assert.Equal(t, "b.txt", relToDir("a/", "a/b.txt"))
	assert.Equal(t, "../c.txt", relToDir("a/", "c.txt"))
}

func TestMissingKeyInLocalOverrideIsInfo(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		".env.example":          "A=\nB=\n",
		".env":                  "A=1\nB=2\n",
		".env.local":            "A=3\n", // overrides only A
		".env.production":       "A=4\n", // a full variant: B missing is a problem
		".env.production.local": "B=5\n", // override: A missing is fine
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	r, err := Check(context.Background(), Deps{FS: platform.OSFS{}, Runner: &platformtest.FakeRunner{}}, dir)
	require.NoError(t, err)

	for _, f := range r.Findings {
		if f.Kind != KindMissingKey {
			continue
		}
		switch f.File {
		case ".env.local", ".env.production.local":
			assert.Equal(t, SeverityInfo, f.Severity, f.File)
		case ".env.production":
			assert.Equal(t, SeverityProblem, f.Severity, f.File)
		default:
			t.Errorf("unexpected missing key in %s", f.File)
		}
	}
}
