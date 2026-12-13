package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/env"
)

func sampleEnvReport() env.Report {
	return env.Report{
		Dir:      "/home/you/api",
		Template: ".env.example",
		Files:    []env.FileInfo{{Name: ".env.example", Role: env.RoleTemplate, Keys: 3}, {Name: ".env", Role: env.RoleEnv, Keys: 3}},
		Findings: []env.Finding{
			{Kind: env.KindMissingKey, Severity: env.SeverityProblem, File: ".env", Key: "PORT", Message: "PORT is in .env.example but missing from .env", Fix: "add PORT=... to .env"},
			{Kind: env.KindEmptyValue, Severity: env.SeverityProblem, File: ".env", Line: 2, Key: "API_KEY", Message: "API_KEY is empty", Fix: "set a value for API_KEY in .env"},
			{Kind: env.KindExtraKey, Severity: env.SeverityInfo, File: ".env", Line: 3, Key: "DEBUG", Message: "DEBUG is not in .env.example", Fix: "document it in .env.example"},
		},
		Problems: 2,
	}
}

func TestRenderEnvGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderEnv(r, sampleEnvReport(), false)
	testutil.Golden(t, "env_plain", buf.Bytes())
}

func TestRenderEnvQuietShowsOnlyProblems(t *testing.T) {
	r, buf := plainRenderer()
	renderEnv(r, sampleEnvReport(), true)
	assert.Contains(t, buf.String(), "PORT is in .env.example")
	assert.NotContains(t, buf.String(), "DEBUG")
	assert.NotContains(t, buf.String(), "/home/you/api")

	r, buf = plainRenderer()
	renderEnv(r, env.Report{Dir: "/x"}, true)
	assert.Empty(t, buf.String(), "a clean check prints nothing with --quiet")
}

func TestEnvMissingKeyExitsCheckFailed(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env.example"), []byte("A=\nB=\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("A=1\n"), 0o600))

	code, out, _ := run(t, "env", dir, "--json")
	assert.Equal(t, apperr.ExitCheckFailed, code)
	assert.Contains(t, out, `"kind": "missing_key"`)

	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("A=1\nB=2\n"), 0o600))
	code, _, _ = run(t, "env", dir)
	assert.Equal(t, apperr.ExitOK, code)
}

func TestEnvHookInstallDryRunWritesNothing(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	gitRepo(t, dir)
	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")

	code, out, _ := run(t, "env", "hook", "install", dir, "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.NoFileExists(t, hook)

	code, _, _ = run(t, "env", "hook", "install", dir, "--yes")
	require.Equal(t, apperr.ExitOK, code)
	data, err := os.ReadFile(hook)
	require.NoError(t, err)
	assert.Equal(t, env.HookScript, string(data))

	// A second install never overwrites: the action is blocked.
	code, out, _ = run(t, "env", "hook", "install", dir, "--yes", "--json")
	require.Equal(t, apperr.ExitOK, code)
	var o struct {
		Data confirm.Outcome `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &o))
	assert.Contains(t, o.Data.Plan.Actions[0].Blocked, "already exists")
}

// `tw env --hook` (the pre-commit hook) passes on .env drift but fails on a
// tracked .env.
func TestEnvHookModeBlocksOnlyLeaks(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	gitRepo(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".env\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env.example"), []byte("A=\nB=\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("A=1\n"), 0o600))

	code, _, _ := run(t, "env", dir)
	assert.Equal(t, apperr.ExitCheckFailed, code, "plain tw env fails on drift")

	code, out, errOut := run(t, "env", "--hook", "--quiet", "--plain", dir)
	assert.Equal(t, apperr.ExitOK, code, errOut)
	assert.Contains(t, out+errOut, "B is in .env.example but missing from .env", "drift is still shown")

	code, out, _ = run(t, "env", "--hook", "--json", dir)
	assert.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, `"severity": "warning"`)

	cmd := exec.CommandContext(t.Context(), "git", "-C", dir, "add", "-f", ".env")
	require.NoError(t, cmd.Run())
	code, _, _ = run(t, "env", "--hook", dir)
	assert.Equal(t, apperr.ExitCheckFailed, code, "a tracked .env blocks the commit")
}
