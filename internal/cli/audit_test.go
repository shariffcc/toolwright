package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/audit"
	"github.com/shariffcc/toolwright/internal/testutil"
)

func TestRenderAuditGolden(t *testing.T) {
	r, buf := plainRenderer()
	at := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	renderAudit(r, audit.Log{
		Path: "/home/you/.local/state/toolwright/audit.jsonl", Matched: 5,
		Entries: []audit.Entry{
			{Time: at, Caller: "cli", Tool: "clean", Action: "clean.apt-cache", Target: "apt-get clean", Result: "done", User: "you", Sudo: true},
			{Time: at.Add(time.Minute), Caller: "cli", Tool: "ports", Action: "ports.kill.pid-4242", Target: "node (pid 4242)", Result: "failed", User: "you"},
			{Time: at.Add(2 * time.Minute), Caller: "mcp", Tool: "ssl", Action: "mcp.ssl", Result: "error", ErrorCode: "check_failed", User: "you"},
		},
	}, time.UTC)
	testutil.Golden(t, "audit_plain", buf.Bytes())
}

// writeAuditLog puts entries in the isolated state dir, oldest in .1.
func writeAuditLog(t *testing.T, rotated, live []audit.Entry) {
	t.Helper()
	dir := filepath.Join(os.Getenv("XDG_STATE_HOME"), "toolwright")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	write := func(name string, entries []audit.Entry, extra string) {
		var b []byte
		for _, e := range entries {
			line, err := json.Marshal(e)
			require.NoError(t, err)
			b = append(append(b, line...), '\n')
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), append(b, extra...), 0o600))
	}
	write("audit.jsonl.1", rotated, "")
	write("audit.jsonl", live, "{truncated\n")
}

func TestAuditJSONFiltersAndWarnsAboutDamage(t *testing.T) {
	isolate(t)
	old := time.Now().Add(-48 * time.Hour)
	recent := time.Now().Add(-time.Hour)
	writeAuditLog(t,
		[]audit.Entry{{Time: old, Caller: "cli", Tool: "clean", Action: "clean.apt-cache", Result: "done"}},
		[]audit.Entry{
			{Time: recent, Caller: "mcp", Tool: "ports", Action: "mcp.ports", Result: "ok", Args: map[string]any{"port": 22.0}},
			{Time: recent, Caller: "cli", Tool: "clean", Action: "clean.caches.pip", Result: "done"},
		})

	code, out, _ := run(t, "audit", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var env struct {
		Data     audit.Log `json:"data"`
		Warnings []string  `json:"warnings"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Len(t, env.Data.Entries, 3)
	assert.Equal(t, "clean.apt-cache", env.Data.Entries[0].Action, "rotated file first")
	assert.Equal(t, 1, env.Data.Damaged)
	require.Len(t, env.Warnings, 1)
	assert.Contains(t, env.Warnings[0], "1 damaged line")

	_, out, _ = run(t, "audit", "--json", "--since", "1d", "--tool", "clean")
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.Len(t, env.Data.Entries, 1)
	assert.Equal(t, "clean.caches.pip", env.Data.Entries[0].Action)

	_, out, _ = run(t, "audit", "--json", "--caller", "mcp")
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.Len(t, env.Data.Entries, 1)
	assert.Equal(t, map[string]any{"port": 22.0}, env.Data.Entries[0].Args)

	_, out, _ = run(t, "audit", "--json", "--limit", "1")
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, 3, env.Data.Matched)
	require.Len(t, env.Data.Entries, 1)
	assert.Equal(t, "clean.caches.pip", env.Data.Entries[0].Action, "the most recent one")
}

func TestAuditUsageErrors(t *testing.T) {
	isolate(t)
	for _, args := range [][]string{
		{"audit", "--caller", "robot"},
		{"audit", "--since", "yesterday"},
		{"audit", "--limit", "-1"},
	} {
		code, _, _ := run(t, args...)
		assert.Equal(t, apperr.ExitUsage, code, args)
	}
}

func TestAuditEmpty(t *testing.T) {
	isolate(t)
	code, out, stderr := run(t, "audit")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Empty(t, out)
	assert.Contains(t, stderr, "no matching audit entries")
}
