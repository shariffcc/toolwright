package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/mcpserver"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/testutil"
)

// logsAllowConfig writes a config whose [mcp] logs_allow is dirs.
func logsAllowConfig(t *testing.T, cfgPath string, dirs ...string) {
	t.Helper()
	quoted := make([]string, len(dirs))
	for i, d := range dirs {
		quoted[i] = fmt.Sprintf("%q", d)
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o750))
	require.NoError(t, os.WriteFile(cfgPath, []byte("[mcp]\nlogs_allow = ["+strings.Join(quoted, ", ")+"]\n"), 0o600))
}

// Over MCP, logs reads files only under /var/log or [mcp] logs_allow,
// judged by where symlinks really point.
func TestMCPLogsOnlyReadsAllowedFiles(t *testing.T) {
	cfgPath := isolate(t)
	allowed, outside := t.TempDir(), t.TempDir()
	logsAllowConfig(t, cfgPath, allowed)
	logsWrite(t, allowed, "app.log", "2026-12-13T10:00:00Z hello from app\n")
	secret := logsWrite(t, outside, "secret.log", "TOP-SECRET-LINE\n")
	require.NoError(t, os.Symlink(secret, filepath.Join(allowed, "escape.log")))
	require.NoError(t, os.Symlink(outside, filepath.Join(allowed, "sub")))
	_, cs := connect(t, setupApp(t), false)

	for _, src := range []string{
		secret,
		filepath.Join(allowed, "escape.log"),
		filepath.Join(allowed, "sub", "secret.log"),
		filepath.Join(allowed, "..", filepath.Base(outside), "secret.log"),
		"/etc/passwd",
	} {
		env := callTool(t, cs, "logs", map[string]any{"sources": []string{src}})
		require.False(t, env.OK, src)
		assert.Equal(t, apperr.CodeUsage, env.Error.Code, src)
		assert.Contains(t, env.Error.Message, "logs_allow", src)
	}
	missing := callTool(t, cs, "logs", map[string]any{"sources": []string{filepath.Join(allowed, "nope.log")}})
	assert.Equal(t, apperr.CodeUsage, missing.Error.Code)

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "logs", Arguments: map[string]any{
		"sources": []string{filepath.Join(allowed, "app.log")},
	}})
	require.NoError(t, err)
	body, err := json.Marshal(res)
	require.NoError(t, err)
	assert.False(t, res.IsError, string(body))
	assert.Contains(t, string(body), "hello from app")
	assert.NotContains(t, string(body), "TOP-SECRET-LINE")
}

// Units are allowed; lines are capped at 200 and follow is not an option.
func TestMCPLogsUnitsCappedAt200(t *testing.T) {
	isolate(t)
	logsReadable(t, true)
	a := setupApp(t)
	cmd := "journalctl --no-pager --quiet --output=json --unit=twloop --lines=200"
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"journalctl": true},
		Responses: map[string]platformtest.Response{cmd: {Stdout: string(testutil.Fixture(t, "systemd/debian-12/journal-unit-json.json"))}},
	}
	a.fs, a.runner = testutil.BootedFS(t), runner
	_, cs := connect(t, a, false)

	env := callTool(t, cs, "logs", map[string]any{"sources": []string{"unit:twloop"}, "lines": 5000})
	require.True(t, env.OK, env.Error)
	assert.Equal(t, []string{cmd}, runner.Calls())
	assert.Contains(t, fmt.Sprint(env.Data), "Failed with result")

	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tool := range res.Tools {
		if tool.Name == "logs" {
			schema, err := json.Marshal(tool.InputSchema)
			require.NoError(t, err)
			assert.NotContains(t, string(schema), "follow")
		}
	}
}

// The path is checked, then opened: a folder swapped for a symlink in
// between must still be refused. The opener checks the opened file itself.
func TestMCPLogsOpenerRechecksSwappedPaths(t *testing.T) {
	cfgPath := isolate(t)
	allowed, outside := t.TempDir(), t.TempDir()
	logsAllowConfig(t, cfgPath, allowed)
	logsWrite(t, outside, "app.log", "TOP-SECRET-LINE\n")
	dir := filepath.Join(allowed, "app")
	require.NoError(t, os.Mkdir(dir, 0o750))
	logsWrite(t, dir, "app.log", "fine\n")
	link := filepath.Join(allowed, "current.log")
	require.NoError(t, os.Symlink(filepath.Join(dir, "app.log"), link))

	a := setupApp(t)
	cfg, err := a.config()
	require.NoError(t, err)
	open := a.logsMCPOpen(cfg)

	// Before the swap both pass the check and open.
	for _, p := range []string{filepath.Join(dir, "app.log"), link} {
		_, err := a.logsAllowed(cfg, p)
		require.NoError(t, err, p)
		f, err := open(p)
		require.NoError(t, err, p)
		require.NoError(t, f.Close())
	}

	// Swap: the folder becomes a symlink to outside, and the file link
	// is pointed outside too.
	require.NoError(t, os.RemoveAll(dir))
	require.NoError(t, os.Symlink(outside, dir))
	require.NoError(t, os.Remove(link))
	require.NoError(t, os.Symlink(filepath.Join(outside, "app.log"), link))
	for _, p := range []string{filepath.Join(dir, "app.log"), link} {
		f, err := open(p)
		if f != nil {
			_ = f.Close()
		}
		require.Error(t, err, p)
		assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err), p)
		assert.Contains(t, err.Error(), "logs_allow", p)
	}
}

// A FIFO in an allowed folder is refused at once instead of blocking the tool.
func TestMCPLogsFIFODoesNotBlock(t *testing.T) {
	cfgPath := isolate(t)
	allowed := t.TempDir()
	logsAllowConfig(t, cfgPath, allowed)
	fifo := filepath.Join(allowed, "pipe.log")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	_, cs := connect(t, setupApp(t), false)

	done := make(chan mcpserver.Result, 1)
	go func() { done <- callTool(t, cs, "logs", map[string]any{"sources": []string{fifo}}) }()
	select {
	case env := <-done:
		require.False(t, env.OK)
		assert.Equal(t, apperr.CodeUsage, env.Error.Code)
		assert.Contains(t, env.Error.Message, "not a regular file")
	case <-time.After(5 * time.Second):
		t.Fatal("the logs tool blocked on a FIFO")
	}
}
