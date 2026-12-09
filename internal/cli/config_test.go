package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
)

// isolate points HOME and XDG_CONFIG_HOME at a temp dir so tests never read
// or write the developer's real config. t.Setenv restores the old values
// when the test ends.
func isolate(t *testing.T) (configPath string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("SUDO_USER", "")
	t.Setenv("NO_COLOR", "")
	return filepath.Join(home, ".config", "toolwright", "config.toml")
}

func TestConfigPathAndShowDefaults(t *testing.T) {
	path := isolate(t)

	code, out, _ := run(t, "config", "path")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Equal(t, path+"\n", out)

	code, out, _ = run(t, "config", "show", "--json")
	require.Equal(t, apperr.ExitOK, code)
	var env struct {
		Data configShow `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.False(t, env.Data.Source.Exists)
	assert.Equal(t, 14, env.Data.Config.SSL.WarnDays)
}

func TestConfigInitDryRunWritesNothing(t *testing.T) {
	path := isolate(t)

	code, _, stderr := run(t, "config", "init", "--dry-run")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, stderr, "would create")
	assert.NoFileExists(t, path)
}

func TestConfigInitOverwriteGoesThroughConfirm(t *testing.T) {
	path := isolate(t)
	code, _, _ := run(t, "config", "init")
	require.Equal(t, apperr.ExitOK, code)
	assert.FileExists(t, path)

	custom := "[ssl]\nwarn_days = 99\n"
	require.NoError(t, os.WriteFile(path, []byte(custom), 0o600))
	unchanged := func() {
		t.Helper()
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, custom, string(b), "existing config must be untouched")
		assert.NoFileExists(t, path+".bak")
	}

	// --dry-run: shows the plan, changes nothing, exit 0.
	code, out, _ := run(t, "config", "init", "--dry-run", "--json")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, `"config.init.overwrite"`)
	assert.Contains(t, out, `"dry_run": true`)
	unchanged()

	// No --yes and stdin is not a terminal: refused with exit 5, no prompt.
	code, out, _ = run(t, "config", "init", "--json")
	assert.Equal(t, apperr.ExitAborted, code)
	assert.Contains(t, out, `"confirmation_required"`)
	unchanged()

	// --yes: overwritten, old file kept as .bak, action audited.
	code, _, _ = run(t, "config", "init", "--yes")
	assert.Equal(t, apperr.ExitOK, code)
	b, err := os.ReadFile(path + ".bak")
	require.NoError(t, err)
	assert.Equal(t, custom, string(b))
	b, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(b), "warn_days = 14")

	auditLog, err := os.ReadFile(filepath.Join(os.Getenv("XDG_STATE_HOME"), "toolwright", "audit.jsonl"))
	require.NoError(t, err)
	assert.Contains(t, string(auditLog), `"action":"config.init.overwrite"`)
	assert.Contains(t, string(auditLog), `"result":"done"`)
}

func TestBrokenConfigOnlyFailsCommandsThatNeedIt(t *testing.T) {
	path := isolate(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte("[general]\ncolor = \"rainbow\"\n"), 0o600))

	code, _, _ := run(t, "version")
	assert.Equal(t, apperr.ExitOK, code, "version must work with a broken config")

	code, _, stderr := run(t, "config", "show")
	assert.Equal(t, apperr.ExitError, code)
	assert.Contains(t, stderr, "general.color")
}

func TestExplicitMissingConfigIsUsageError(t *testing.T) {
	isolate(t)
	code, _, _ := run(t, "config", "show", "--config", "/definitely/missing.toml")
	assert.Equal(t, apperr.ExitUsage, code)
}

func TestConfigEditRequiresTerminal(t *testing.T) {
	isolate(t)
	code, _, _ := run(t, "config", "edit")
	assert.Equal(t, apperr.ExitUsage, code)
}
