package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/mcpserver"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/testutil"
)

// mcpExposed is PLAN.md §5.7's read-only list, limited to the tools built so
// far. A new command adds its name here in the step that builds it; a
// destructive or never-exposed command must never appear.
var mcpExposed = []string{"audit", "boot", "cron", "disk", "dns", "docker", "env", "http", "logs", "net", "ports", "proc", "repos", "service", "snapshot", "ssh", "ssl", "sys", "updates"}

// mcpNetwork are the exposed tools that use the network: --offline hides them.
var mcpNetwork = []string{"dns", "http", "ssl"} // net stays with --offline, local-only

// neverExposed are commands PLAN.md §5.7 forbids over MCP.
var neverExposed = []string{"kill", "clean", "pull", "prune", "hook", "config", "dupes", "save", "run", "saved", "share", "history"}

// setupApp builds an app the way Execute does, for in-process MCP tests.
func setupApp(t *testing.T) *app {
	t.Helper()
	a := &app{
		stdin: strings.NewReader(""), stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{},
		tool: "mcp", log: slog.New(slog.DiscardHandler),
		fs: platform.OSFS{}, runner: platform.ExecRunner{}, getenv: os.Getenv,
	}
	require.NoError(t, a.setup())
	return a
}

// connect starts tw's MCP server in-process and connects a real MCP client
// over in-memory transports.
func connect(t *testing.T, a *app, offline bool) (*mcpserver.Server, *mcp.ClientSession) {
	t.Helper()
	cfg, err := a.config()
	require.NoError(t, err)
	srv := a.newMCPServer(cfg, offline)

	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := srv.MCP().Connect(ctx, serverT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, clientT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return srv, cs
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		assert.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
	}
	return names
}

func TestMCPExposesExactlyTheReadOnlyTools(t *testing.T) {
	isolate(t)
	_, cs := connect(t, setupApp(t), false)
	names := toolNames(t, cs)
	assert.ElementsMatch(t, mcpExposed, names)
	// Substring match, so a tool named e.g. "proc_kill" or "repos_prune"
	// would be caught too, not only one named exactly "kill".
	for _, forbidden := range neverExposed {
		for _, name := range names {
			assert.NotContains(t, name, forbidden, "MCP tool %q looks like a forbidden command", name)
		}
	}
}

func TestMCPOfflineHidesNetworkTools(t *testing.T) {
	isolate(t)
	_, cs := connect(t, setupApp(t), true)
	var offline []string
	for _, name := range mcpExposed {
		if !slices.Contains(mcpNetwork, name) {
			offline = append(offline, name)
		}
	}
	assert.ElementsMatch(t, offline, toolNames(t, cs))
}

func TestMCPInputsLeaveOutWriteFlags(t *testing.T) {
	isolate(t)
	_, cs := connect(t, setupApp(t), false)
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tool := range res.Tools {
		schema, err := json.Marshal(tool.InputSchema)
		require.NoError(t, err)
		for _, flag := range []string{`"fetch"`, `"file"`, `"follow"`, `"yes"`, `"force"`} {
			assert.NotContains(t, string(schema), flag, "%s must not accept %s", tool.Name, flag)
		}
	}
}

// callTool calls a tool and decodes tw's envelope.
func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) mcpserver.Result {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	var env mcpserver.Result
	require.NoError(t, json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &env))
	assert.Equal(t, !env.OK, res.IsError)
	return env
}

func TestMCPCallsAreAudited(t *testing.T) {
	isolate(t)
	_, cs := connect(t, setupApp(t), false)
	port := listen(t)

	env := callTool(t, cs, "ports", map[string]any{"port": port})
	assert.True(t, env.OK, env.Error)
	assert.Equal(t, "ports", env.Tool)

	bad := callTool(t, cs, "ports", map[string]any{"port": 70000})
	assert.Equal(t, apperr.CodeUsage, bad.Error.Code)

	log, err := os.ReadFile(filepath.Join(os.Getenv("XDG_STATE_HOME"), "toolwright", "audit.jsonl"))
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(log)), "\n")
	require.Len(t, lines, 2)
	assert.Contains(t, lines[0], `"caller":"mcp"`)
	assert.Contains(t, lines[0], `"tool":"ports"`)
	assert.Contains(t, lines[0], fmt.Sprintf(`"args":{"port":%d}`, port))
	assert.Contains(t, lines[1], `"error_code":"usage"`)
}

// The SDK runs tool calls concurrently; run with -race to catch shared state.
func TestMCPParallelCalls(t *testing.T) {
	isolate(t)
	_, cs := connect(t, setupApp(t), false)
	port := listen(t)
	dir := t.TempDir()

	const n = 10
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if i%2 == 0 {
				_, err = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "ports", Arguments: map[string]any{"port": port}})
			} else {
				_, err = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "disk", Arguments: map[string]any{"path": dir}})
			}
			assert.NoError(t, err)
		}()
	}
	wg.Wait()

	log, err := os.ReadFile(filepath.Join(os.Getenv("XDG_STATE_HOME"), "toolwright", "audit.jsonl"))
	require.NoError(t, err)
	assert.Len(t, strings.Split(strings.TrimSpace(string(log)), "\n"), n)
}

func TestMCPAuditFailureWarnsOnce(t *testing.T) {
	isolate(t)
	// A file where the state directory should be: every audit write fails.
	blocker := filepath.Join(t.TempDir(), "state")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	t.Setenv("XDG_STATE_HOME", blocker)

	a := setupApp(t)
	var logs bytes.Buffer
	a.log = slog.New(slog.NewTextHandler(&logs, nil)) // slog handlers serialize writes
	_, cs := connect(t, a, false)
	port := listen(t)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "ports", Arguments: map[string]any{"port": port}})
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	assert.Equal(t, 1, strings.Count(logs.String(), "could not write audit log"))
}

// A real listener whose command line holds a password and a URL with
// credentials: the ports tool must return it redacted (redaction happens
// centrally in mcpserver, for every tool).
func TestMCPPortsCommandLineIsRedacted(t *testing.T) {
	isolate(t)
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	script := `import socket,sys,time
s=socket.socket(); s.bind(("127.0.0.1",0)); s.listen()
print(s.getsockname()[1], flush=True); time.sleep(30)`
	cmd := exec.CommandContext(t.Context(), py, "-c", script, "--password=hunter2", "https://u:p@h/x?t=1")
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var port int
	_, err = fmt.Fscan(stdout, &port)
	require.NoError(t, err)

	_, cs := connect(t, setupApp(t), false)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "ports", Arguments: map[string]any{"port": port}})
	require.NoError(t, err)
	body, err := json.Marshal(res)
	require.NoError(t, err)
	assert.Contains(t, string(body), "--password=[redacted]", "the listener was found")
	for _, leak := range []string{"hunter2", "u:p@", "t=1"} {
		assert.NotContains(t, string(body), leak)
	}
}

// withProjectRoots writes a config whose [general] project_roots are roots.
func withProjectRoots(t *testing.T, cfgPath string, roots ...string) {
	t.Helper()
	quoted := make([]string, len(roots))
	for i, r := range roots {
		quoted[i] = fmt.Sprintf("%q", r)
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o750))
	require.NoError(t, os.WriteFile(cfgPath,
		[]byte("[general]\nproject_roots = ["+strings.Join(quoted, ", ")+"]\n"), 0o600))
}

// repos and env run git, which reads the repo's own config: over MCP they
// only look inside [general] project_roots, symlinks resolved.
func TestMCPReposAndEnvStayInsideProjectRoots(t *testing.T) {
	cfgPath := isolate(t)
	root, outside := t.TempDir(), t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "app"), 0o750))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "escape")))
	withProjectRoots(t, cfgPath, root)
	_, cs := connect(t, setupApp(t), false)

	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"env", map[string]any{"dir": outside}},
		{"env", map[string]any{"dir": filepath.Join(root, "escape")}},
		{"env", map[string]any{"dir": filepath.Join(root, "app", "..", "..")}},
		{"repos", map[string]any{"dirs": []string{root, outside}}},
		{"repos", map[string]any{"dirs": []string{filepath.Join(root, "escape")}}},
	} {
		env := callTool(t, cs, c.tool, c.args)
		require.False(t, env.OK, "%s %v", c.tool, c.args)
		assert.Equal(t, apperr.CodeUsage, env.Error.Code)
		assert.Contains(t, env.Error.Message, "project_roots")
	}

	assert.True(t, callTool(t, cs, "env", map[string]any{"dir": filepath.Join(root, "app")}).OK)
	assert.True(t, callTool(t, cs, "repos", map[string]any{"dirs": []string{root}}).OK)
}

// The env tool's description promises values are never shown.
func TestMCPEnvNeverShowsValues(t *testing.T) {
	dir := t.TempDir()
	withProjectRoots(t, isolate(t), dir)
	secrets := []string{"AKIAIOSFODNN7EXAMPLE", "hunter2-correct-horse"}
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"),
		[]byte("AWS_ACCESS_KEY_ID="+secrets[0]+"\nDB_PASSWORD="+secrets[1]+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env.example"),
		[]byte("AWS_ACCESS_KEY_ID=\n"), 0o600)) // DB_PASSWORD missing: a finding naming the key
	_, cs := connect(t, setupApp(t), false)

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "env", Arguments: map[string]any{"dir": dir}})
	require.NoError(t, err)
	body, err := json.Marshal(res) // text and structured content both
	require.NoError(t, err)
	assert.Contains(t, string(body), "DB_PASSWORD") // keys may be shown, values never
	for _, s := range secrets {
		assert.NotContains(t, string(body), s)
	}
}

func TestMCPOutputLimitFromConfig(t *testing.T) {
	cfgPath := isolate(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o750))
	require.NoError(t, os.WriteFile(cfgPath, []byte("[mcp]\nmax_output = \"1K\"\n"), 0o600))

	// Many directories under a temp folder make disk's lists long.
	root := t.TempDir()
	for i := range 60 {
		dir := filepath.Join(root, fmt.Sprintf("directory-with-a-long-name-%02d", i))
		require.NoError(t, os.MkdirAll(dir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "f"), bytes.Repeat([]byte("x"), 8192), 0o600))
	}
	_, cs := connect(t, setupApp(t), false)
	env := callTool(t, cs, "disk", map[string]any{"path": root, "top": 60})
	assert.True(t, env.OK, env.Error)
	assert.True(t, env.Truncated)
	assert.Contains(t, env.Hint, "1 KiB")
	body, err := json.Marshal(env)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(body), 1024)
}

// runAsTW starts this test binary as `tw <args...>` (see TestMain) with
// pipes for stdin and stdout.
func runAsTW(t *testing.T, args ...string) (*exec.Cmd, io.WriteCloser, *bufio.Reader) {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0]) //nolint:gosec // the test binary itself
	cmd.Env = append(os.Environ(), execArgsEnv+"="+string(raw))
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	return cmd, stdin, bufio.NewReader(stdout)
}

// TestMCPStdoutCarriesOnlyJSONRPC runs `tw mcp` as a real process: any
// stray print to stdout (by tw or a library) would corrupt the protocol
// stream. In-memory transports cannot catch that; this can.
func TestMCPStdoutCarriesOnlyJSONRPC(t *testing.T) {
	isolate(t)
	cmd, stdin, stdout := runAsTW(t, "mcp")

	requests := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"sys","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"repos","arguments":{"dirs":["/nonexistent"]}}}`,
	}
	for _, r := range requests {
		_, err := io.WriteString(stdin, r+"\n")
		require.NoError(t, err)
	}

	answered := map[float64]bool{}
	for len(answered) < 4 {
		line, err := stdout.ReadBytes('\n')
		require.NoError(t, err, "server stopped early; got %v", answered)
		var msg map[string]any
		require.NoError(t, json.Unmarshal(line, &msg), "not JSON on stdout: %q", line)
		assert.Equal(t, "2.0", msg["jsonrpc"], "not JSON-RPC: %s", line)
		if id, ok := msg["id"].(float64); ok {
			answered[id] = true
		}
	}

	// Closing stdin is how a client disconnects: tw must exit 0.
	require.NoError(t, stdin.Close())
	rest, err := io.ReadAll(stdout)
	require.NoError(t, err)
	assert.Empty(t, strings.TrimSpace(string(rest)), "nothing after the last answer")
	require.NoError(t, cmd.Wait())
}

func TestMCPInstallGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderMCPSetup(r, mcpSetupFor("tw", false))
	testutil.Golden(t, "mcp_install_plain", buf.Bytes())

	b, err := json.MarshalIndent(mcpSetupFor("toolwright", true), "", "  ")
	require.NoError(t, err)
	testutil.Golden(t, "mcp_install_json", append(b, '\n'))
}

func TestMCPInstallCommand(t *testing.T) {
	isolate(t)
	code, out, _ := run(t, "mcp", "install", "claude")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, "claude mcp add toolwright -- tw mcp")

	code, _, _ = run(t, "mcp", "install", "cursor")
	assert.Equal(t, apperr.ExitUsage, code)
	code, _, _ = run(t, "mcp", "install")
	assert.Equal(t, apperr.ExitUsage, code)
	code, _, _ = run(t, "mcp", "extra-arg")
	assert.Equal(t, apperr.ExitUsage, code)
}

// Exit-3 commands report a failed check over MCP too: ok false, isError
// true (callTool checks that), error code check_failed, data still there.
func TestMCPFailedChecksAreErrors(t *testing.T) {
	isolate(t)
	a := setupApp(t)
	a.fs, a.runner = testutil.BootedFS(t), serviceFixtureRunner(t)
	_, cs := connect(t, a, true)
	for _, args := range []map[string]any{{}, {"name": "twfail.service"}} {
		env := callTool(t, cs, "service", args)
		assert.False(t, env.OK, args)
		require.NotNil(t, env.Error, args)
		assert.Equal(t, apperr.CodeCheckFailed, env.Error.Code, args)
		assert.NotNil(t, env.Data, args)
	}

	a = setupApp(t)
	a.fs, a.runner = updatesRoot(t), aptRunner(t, string(testutil.Fixture(t, "apt/ubuntu-24.04/dist-upgrade-sim.txt")))
	_, cs = connect(t, a, true)
	env := callTool(t, cs, "updates", nil)
	assert.False(t, env.OK)
	require.NotNil(t, env.Error)
	assert.Equal(t, apperr.CodeCheckFailed, env.Error.Code)
}
