package cli

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
)

// The ssh tool reports keys by fingerprint and never returns key material.
func TestMCPSSHNeverReturnsKeyMaterial(t *testing.T) {
	isolate(t)
	sshReadable(t, true)
	fsys, sshDir := sshHome(t)
	body := sshTestKey(t, sshDir, "id_ed25519", 0o600)
	a := setupApp(t)
	a.fs, a.runner = fsys, sshRunner(t)
	_, cs := connect(t, a, false)

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "ssh", Arguments: map[string]any{}})
	require.NoError(t, err)
	out, err := json.Marshal(res) // text and structured content both
	require.NoError(t, err)
	assert.False(t, res.IsError, string(out))
	assert.Contains(t, string(out), "SHA256:")
	assert.NotContains(t, string(out), body)
	assert.NotContains(t, string(out), "NOT-A-REAL-PRIVATE-BODY")
}

func TestMCPSSHUnsafeKeyIsCheckFailed(t *testing.T) {
	isolate(t)
	sshReadable(t, false)
	fsys, sshDir := sshHome(t)
	sshTestKey(t, sshDir, "id_ed25519", 0o640)
	a := setupApp(t)
	a.fs, a.runner = fsys, sshRunner(t)
	_, cs := connect(t, a, false)

	env := callTool(t, cs, "ssh", map[string]any{})
	require.False(t, env.OK)
	assert.Equal(t, apperr.CodeCheckFailed, env.Error.Code)
	assert.NotNil(t, env.Data, "the report is still returned")
}
