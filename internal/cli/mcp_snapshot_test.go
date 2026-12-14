package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
)

// snapshotDirState lists the snapshot folder with sizes and times, to
// prove an MCP call changed nothing in it.
func snapshotDirState(t *testing.T, dir string) map[string]string {
	t.Helper()
	des, err := os.ReadDir(dir)
	require.NoError(t, err)
	state := map[string]string{}
	for _, de := range des {
		info, err := de.Info()
		require.NoError(t, err)
		state[de.Name()] = info.ModTime().String() + "/" + info.Mode().String()
	}
	return state
}

func TestMCPSnapshotListAndDiffNeverWrite(t *testing.T) {
	f := snapshotNewFake(t)
	snapshotFixClock(t, time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC))
	code, _, stderr := f.run(t, "snapshot", "before")
	require.Equal(t, apperr.ExitOK, code, stderr)
	before := snapshotDirState(t, f.dir())

	a := setupApp(t)
	a.fs, a.runner = platform.OSFS{Root: f.root}, f.runner
	_, cs := connect(t, a, false)

	env := callTool(t, cs, "snapshot", map[string]any{})
	require.True(t, env.OK, env.Error)
	raw, err := json.Marshal(env.Data)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "20261214T090000Z-before.json")

	env = callTool(t, cs, "snapshot", map[string]any{"action": "diff"})
	require.True(t, env.OK, env.Error)
	raw, err = json.Marshal(env.Data)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"changes":0`)

	env = callTool(t, cs, "snapshot", map[string]any{"action": "diff", "a": "before", "b": "before"})
	require.True(t, env.OK, env.Error)

	// Anything that would save or delete is refused.
	for _, action := range []string{"rm", "create", "save", "delete"} {
		env = callTool(t, cs, "snapshot", map[string]any{"action": action, "a": "before"})
		assert.False(t, env.OK, action)
		assert.Equal(t, apperr.CodeUsage, env.Error.Code, action)
	}
	env = callTool(t, cs, "snapshot", map[string]any{"action": "diff", "b": "before"})
	assert.Equal(t, apperr.CodeUsage, env.Error.Code)
	env = callTool(t, cs, "snapshot", map[string]any{"action": "diff", "a": "../../etc/passwd"})
	assert.Equal(t, apperr.CodeNotFound, env.Error.Code)

	// An unknown option (e.g. a name to save) is refused by the schema.
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "snapshot", Arguments: map[string]any{"name": "x"}})
	if err == nil {
		assert.True(t, res.IsError)
	}

	assert.Equal(t, before, snapshotDirState(t, f.dir()), "the MCP tool never creates or removes a snapshot")
	_, err = os.Stat(filepath.Join(f.dir(), "20261214T090000Z-before.json"))
	assert.NoError(t, err)
}

// The tool's input schema has only list/diff inputs: no name to save, no
// rm path.
func TestMCPSnapshotSchema(t *testing.T) {
	isolate(t)
	_, cs := connect(t, setupApp(t), false)
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	idx := slices.IndexFunc(res.Tools, func(tl *mcp.Tool) bool { return tl.Name == "snapshot" })
	require.GreaterOrEqual(t, idx, 0)
	tool := res.Tools[idx]
	assert.True(t, tool.Annotations.ReadOnlyHint)
	assert.False(t, *tool.Annotations.OpenWorldHint, "not a network tool")

	schema, err := json.Marshal(tool.InputSchema)
	require.NoError(t, err)
	var parsed struct {
		Properties map[string]any `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(schema, &parsed))
	keys := make([]string, 0, len(parsed.Properties))
	for k := range parsed.Properties {
		keys = append(keys, k)
	}
	assert.ElementsMatch(t, []string{"action", "a", "b"}, keys)

	// Offline keeps it: it never uses the network.
	_, csOff := connect(t, setupApp(t), true)
	assert.Contains(t, toolNames(t, csOff), "snapshot")
}
