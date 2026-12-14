package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/config"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	dnscheck "github.com/shariffcc/toolwright/internal/tools/dns"
	netinfo "github.com/shariffcc/toolwright/internal/tools/net"
)

func TestMCPNetToolsPresence(t *testing.T) {
	isolate(t)
	_, cs := connect(t, setupApp(t), false)
	names := toolNames(t, cs)
	for _, name := range []string{"net", "dns", "http"} {
		assert.Contains(t, names, name)
	}

	// --offline hides dns and http; net stays, forced to its local half.
	_, cs = connect(t, setupApp(t), true)
	names = toolNames(t, cs)
	assert.Contains(t, names, "net")
	assert.NotContains(t, names, "dns")
	assert.NotContains(t, names, "http")
}

func TestMCPNetInputsAreReadOnly(t *testing.T) {
	isolate(t)
	_, cs := connect(t, setupApp(t), false)
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tool := range res.Tools {
		if tool.Name != "http" {
			continue
		}
		schema, err := json.Marshal(tool.InputSchema)
		require.NoError(t, err)
		assert.NotContains(t, string(schema), "insecure", "certificate checks cannot be switched off over MCP")
	}
}

// mcpNetData decodes a tool result's data into v.
func mcpNetData(t *testing.T, data any, v any) {
	t.Helper()
	b, err := json.Marshal(data)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(b, v))
}

func TestMCPNetOfflineForcesLocal(t *testing.T) {
	isolate(t)
	a := setupApp(t)
	// Set before connect: newMCPServer copies the app.
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "etc"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "etc", "resolv.conf"), []byte("nameserver 192.168.1.1\n"), 0o644))
	a.fs = platform.OSFS{Root: root}
	a.runner = &platformtest.FakeRunner{}
	_, cs := connect(t, a, true)

	env := callTool(t, cs, "net", map[string]any{"local": false})
	require.True(t, env.OK, env.Error)
	var rep netinfo.Report
	mcpNetData(t, env.Data, &rep)
	assert.True(t, rep.Local, "--offline forces local mode whatever the input says")
	assert.Empty(t, rep.Public)
	assert.Empty(t, rep.Latency)
	assert.Equal(t, []string{"192.168.1.1"}, rep.DNS.Servers)
}

// mcpNetAllowPrivate writes a config with [mcp] allow_private_targets,
// so the tools may reach this test's servers on 127.0.0.1.
func mcpNetAllowPrivate(t *testing.T, cfgPath string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o700))
	require.NoError(t, os.WriteFile(cfgPath, []byte("[mcp]\nallow_private_targets = true\n"), 0o600))
}

func TestMCPDNSWithLocalResolver(t *testing.T) {
	mcpNetAllowPrivate(t, isolate(t))
	_, cs := connect(t, setupApp(t), false)
	addr := dnsTestServer(t, "mail.example.com.")

	env := callTool(t, cs, "dns", map[string]any{"domain": "example.com", "types": []string{"MX"}, "resolvers": []string{addr}})
	require.True(t, env.OK, env.Error)
	var rep dnscheck.Report
	mcpNetData(t, env.Data, &rep)
	assert.Equal(t, []string{"10 mail.example.com."}, rep.Results[0].Groups[0].Values)

	bad := callTool(t, cs, "dns", map[string]any{})
	assert.Equal(t, apperr.CodeUsage, bad.Error.Code)
}

func TestMCPHTTPResultIsRedacted(t *testing.T) {
	mcpNetAllowPrivate(t, isolate(t))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// tw never sends credentials, even when the URL holds them.
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Empty(t, r.Header.Get("Cookie"))
		if r.URL.Path == "/start" {
			// A relative location with a secret in its query string.
			http.Redirect(w, r, "/next?sig=s3cr3t-sig", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	_, cs := connect(t, setupApp(t), false)

	target := fmt.Sprintf("http://alice:pa55word@%s/start?token=s3cr3t-token#frag", srv.Listener.Addr())
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "http", Arguments: map[string]any{"url": target}})
	require.NoError(t, err)
	text := res.Content[0].(*mcp.TextContent).Text
	for _, secret := range []string{"pa55word", "alice", "s3cr3t-token", "s3cr3t-sig", "frag"} {
		assert.NotContains(t, text, secret)
	}
	env := callTool(t, cs, "http", map[string]any{"url": target})
	assert.True(t, env.OK, env.Error)

	bad := callTool(t, cs, "http", map[string]any{"url": srv.URL, "method": "POST"})
	assert.Equal(t, apperr.CodeUsage, bad.Error.Code)
}

func TestMCPNetToolsRefusePrivateTargetsByDefault(t *testing.T) {
	isolate(t)
	hit := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit <- struct{}{} }))
	defer srv.Close()
	_, cs := connect(t, setupApp(t), false)

	for _, target := range []string{srv.URL, "http://169.254.169.254/latest/meta-data/", "http://[::1]:9/", "http://10.0.0.1/", "http://0.0.0.0:9/"} {
		env := callTool(t, cs, "http", map[string]any{"url": target})
		require.NotNil(t, env.Error, target)
		assert.Equal(t, apperr.CodeUsage, env.Error.Code, target)
		assert.Contains(t, env.Error.Message, "allow_private_targets", target)
	}
	select {
	case <-hit:
		t.Fatal("the loopback server was contacted")
	default:
	}

	for _, r := range []string{"127.0.0.1:53", "192.168.1.1", "fd00::53"} {
		env := callTool(t, cs, "dns", map[string]any{"domain": "example.com", "resolvers": []string{r}})
		require.NotNil(t, env.Error, r)
		assert.Equal(t, apperr.CodeUsage, env.Error.Code, r)
		assert.Contains(t, env.Error.Message, "allow_private_targets", r)
	}
}

func TestMCPNetGuardIsMCPOnly(t *testing.T) {
	// The CLI reaches loopback as before; only MCP passes the guard.
	isolate(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	code, _, _ := run(t, "http", srv.URL)
	assert.Equal(t, apperr.ExitOK, code)

	cfg := config.Default()
	assert.NotNil(t, netMCPGuard(cfg), "blocked by default")
	cfg.MCP.AllowPrivateTargets = true
	assert.Nil(t, netMCPGuard(cfg), "allowed with the setting")
}
