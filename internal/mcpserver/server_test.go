package mcpserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/audit"
	"github.com/shariffcc/toolwright/internal/output"
)

type echoIn struct {
	Count int    `json:"count,omitempty" jsonschema:"how many items to return"`
	Word  string `json:"word,omitempty"`
}

type listData struct {
	Items []string `json:"items"`
	Total int      `json:"total"`
}

// listener has the shape of a ports result: a process command line is
// exactly where passwords show up.
type listener struct {
	Port    int    `json:"port"`
	PID     int    `json:"pid"`
	Cmdline string `json:"cmdline"`
}

// testServer registers a few fake tools and connects a real MCP client to
// it over in-memory transports.
func testServer(t *testing.T, opts Options) (*Server, *mcp.ClientSession, *[]audit.Entry) {
	t.Helper()
	var entries []audit.Entry
	opts.Version = "1.1.0-test"
	opts.Audit = func(e audit.Entry) { entries = append(entries, e) }
	s := New(opts)

	Add(s, Spec{Name: "list", Description: "returns count items"}, func(_ context.Context, in echoIn) Outcome {
		items := make([]string, in.Count)
		for i := range items {
			items[i] = strings.Repeat("x", 100)
		}
		return Outcome{Data: listData{Items: items, Total: in.Count}, Warnings: []string{"a warning"}}
	})
	Add(s, Spec{Name: "fail"}, func(context.Context, echoIn) Outcome {
		return Outcome{Data: listData{}, Err: apperr.New(apperr.CodeCheckFailed, "2 problems")}
	})
	Add(s, Spec{Name: "boom"}, func(context.Context, echoIn) Outcome { panic("kaboom") })
	Add(s, Spec{Name: "online", Network: true}, func(context.Context, echoIn) Outcome { return Outcome{} })
	Add(s, Spec{Name: "slow"}, func(ctx context.Context, _ echoIn) Outcome {
		<-ctx.Done() // like a disk scan of / that honours ctx
		return Outcome{Err: ctx.Err()}
	})
	Add(s, Spec{Name: "ports"}, func(context.Context, echoIn) Outcome {
		return Outcome{
			Data:     []listener{{Port: 3000, PID: 42, Cmdline: "node server.js --password=hunter2 --db https://u:p@h/x?t=1"}},
			Warnings: []string{"pid 7: mysqld --password hunter2"},
			Err:      apperr.Usage("bad target https://admin:hunter2@h/x?t=1"),
		}
	})

	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := s.MCP().Connect(ctx, serverT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	cs, err := client.Connect(ctx, clientT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return s, cs, &entries
}

// call invokes a tool and decodes the envelope from the text content.
func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (Result, *mcp.CallToolResult) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	require.Len(t, res.Content, 1)
	text := res.Content[0].(*mcp.TextContent).Text
	var out Result
	require.NoError(t, json.Unmarshal([]byte(text), &out), text)
	return out, res
}

func TestToolResultIsTheCLIEnvelope(t *testing.T) {
	_, cs, entries := testServer(t, Options{MaxOutput: DefaultMaxOutput})
	res, raw := call(t, cs, "list", map[string]any{"count": 3})

	assert.False(t, raw.IsError)
	assert.Equal(t, "list", res.Tool)
	assert.Equal(t, "1.1.0-test", res.Version)
	assert.True(t, res.OK)
	assert.Equal(t, []string{"a warning"}, res.Warnings)
	assert.False(t, res.Truncated)
	assert.Nil(t, res.Error)
	data, _ := json.Marshal(res.Data)
	assert.JSONEq(t, `{"items":["`+strings.Repeat("x", 100)+`","`+strings.Repeat("x", 100)+`","`+strings.Repeat("x", 100)+`"],"total":3}`, string(data))

	require.Len(t, *entries, 1)
	e := (*entries)[0]
	assert.Equal(t, audit.Entry{Caller: "mcp", Tool: "list", Action: "mcp.list", Kind: "read", Result: "ok",
		Args: map[string]any{"count": 3.0}}, e)
}

func TestToolErrorKeepsDataAndCode(t *testing.T) {
	_, cs, entries := testServer(t, Options{})
	res, raw := call(t, cs, "fail", nil)
	assert.True(t, raw.IsError, "an agent must see that the check failed")
	assert.False(t, res.OK)
	require.NotNil(t, res.Error)
	assert.Equal(t, apperr.CodeCheckFailed, res.Error.Code)
	assert.NotNil(t, res.Data)

	e := (*entries)[0]
	assert.Equal(t, "error", e.Result)
	assert.Equal(t, "check_failed", e.ErrorCode)
	assert.Nil(t, e.Args)
}

func TestPanicBecomesInternalError(t *testing.T) {
	_, cs, _ := testServer(t, Options{})
	res, raw := call(t, cs, "boom", nil)
	assert.True(t, raw.IsError)
	assert.Equal(t, apperr.CodeInternal, res.Error.Code)
	assert.Equal(t, "tool boom crashed: kaboom", res.Error.Message, "no stack trace for the client")

	// The server is still alive.
	res, _ = call(t, cs, "list", map[string]any{"count": 1})
	assert.True(t, res.OK)
}

func TestUnknownArgumentIsRejectedAndAudited(t *testing.T) {
	_, cs, entries := testServer(t, Options{})
	res, raw := call(t, cs, "list", map[string]any{"fetch": true})
	assert.True(t, raw.IsError, "options a tool does not declare are refused, not ignored")
	assert.Equal(t, "list", res.Tool)
	require.NotNil(t, res.Error)
	assert.Equal(t, apperr.CodeUsage, res.Error.Code)
	assert.Contains(t, res.Error.Message, "fetch")

	require.Len(t, *entries, 1, "a refused call is audited too")
	assert.Equal(t, "usage", (*entries)[0].ErrorCode)
	assert.Equal(t, map[string]any{"fetch": true}, (*entries)[0].Args)
}

func TestUnknownToolIsAudited(t *testing.T) {
	_, cs, entries := testServer(t, Options{Offline: true})
	_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "online"})
	assert.Error(t, err, "hidden with --offline, so it does not exist")
	require.Len(t, *entries, 1)
	assert.Equal(t, "online", (*entries)[0].Tool)
	assert.Equal(t, "error", (*entries)[0].Result)
}

func TestOfflineHidesNetworkTools(t *testing.T) {
	s, cs, _ := testServer(t, Options{Offline: true})
	assert.Equal(t, []string{"boom", "fail", "list", "ports", "slow"}, s.Names())
	tools, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tool := range tools.Tools {
		assert.NotEqual(t, "online", tool.Name)
		assert.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
	}

	s, _, _ = testServer(t, Options{})
	assert.Contains(t, s.Names(), "online")
}

func TestOutputLimitCutsTheLargestList(t *testing.T) {
	_, cs, _ := testServer(t, Options{MaxOutput: 2048})
	res, raw := call(t, cs, "list", map[string]any{"count": 100})
	assert.False(t, raw.IsError, "a cut result is still a successful call")
	assert.True(t, res.OK)
	assert.True(t, res.Truncated)
	assert.Contains(t, res.Hint, "data.items cut from 100 to")
	assert.Contains(t, res.Hint, "2 KiB")

	body, err := json.Marshal(res)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(body), 2048)
	var data listData
	b, _ := json.Marshal(res.Data)
	require.NoError(t, json.Unmarshal(b, &data))
	assert.NotEmpty(t, data.Items)
	assert.Equal(t, 100, data.Total, "fields other than the cut list are kept")
}

func TestFitNestedAndHopeless(t *testing.T) {
	data := map[string]any{
		"repos": []any{
			map[string]any{"name": "a", "files": []any{strings.Repeat("f", 50), strings.Repeat("g", 50)}},
			map[string]any{"name": "b", "files": []any{strings.Repeat("h", 2000)}},
		},
	}
	res := fit(Result{Envelope: envelope(data)}, 400)
	assert.True(t, res.Truncated)
	assert.LessOrEqual(t, encodedSize(res), 400)
	assert.Contains(t, res.Hint, "data.repos")

	// A single huge string cannot be cut down: data is dropped.
	res = fit(Result{Envelope: envelope(map[string]any{"blob": strings.Repeat("z", 5000)})}, 300)
	assert.True(t, res.Truncated)
	assert.Nil(t, res.Data)
	assert.Contains(t, res.Hint, "data omitted")

	// No limit, or small enough: unchanged.
	small := Result{Envelope: envelope(map[string]any{"a": 1})}
	assert.Equal(t, small, fit(small, 0))
	assert.Equal(t, small, fit(small, 1000))
}

func envelope(data any) output.Envelope {
	return output.NewEnvelope("t", "v", data, nil, nil)
}

func TestPanicStackGoesToDebugLogOnly(t *testing.T) {
	var logs strings.Builder
	_, cs, entries := testServer(t, Options{Log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	call(t, cs, "boom", nil)
	assert.Contains(t, logs.String(), "runtime/debug.Stack")
	require.Len(t, *entries, 1)
	assert.Equal(t, "tool boom crashed: kaboom", (*entries)[0].Error)
}

func TestCallDeadline(t *testing.T) {
	_, cs, _ := testServer(t, Options{CallTimeout: 50 * time.Millisecond})
	start := time.Now()
	res, _ := call(t, cs, "slow", nil)
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Equal(t, apperr.CodeInternal, res.Error.Code)
	assert.Contains(t, res.Error.Message, "did not finish within 50ms")
}

// Every tool's output is redacted centrally: data, warnings and the error.
func TestOutputIsRedacted(t *testing.T) {
	_, cs, entries := testServer(t, Options{})
	res, raw := call(t, cs, "ports", nil)
	body, err := json.Marshal(raw) // text and structured content
	require.NoError(t, err)
	for _, leak := range []string{"hunter2", "u:p@", "t=1"} {
		assert.NotContains(t, string(body), leak)
	}
	assert.Equal(t, "node server.js --password=[redacted] --db https://h/x",
		res.Data.([]any)[0].(map[string]any)["cmdline"])
	assert.EqualValues(t, 3000, res.Data.([]any)[0].(map[string]any)["port"], "numbers stay numbers")
	assert.Equal(t, []string{"pid 7: mysqld --password [redacted]"}, res.Warnings)
	assert.Equal(t, "bad target https://h/x", res.Error.Message)
	require.Len(t, *entries, 1)
	assert.NotContains(t, (*entries)[0].Error, "hunter2")
}
