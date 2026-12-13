// Package mcpserver runs Toolwright's read-only MCP server (`tw mcp`).
//
// It only provides the machinery: registering tools, turning each call into
// the same JSON envelope the CLI prints, enforcing the output limit and
// writing the audit log. Which tools exist, and the functions they call, are
// wired in internal/cli, next to the commands that call the very same
// functions. So there is no second code path (PLAN.md §5.7).
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"runtime/debug"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/audit"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/redact"
)

// DefaultCallTimeout bounds one tool call, so a slow scan (disk on /, many
// repos) cannot keep the server busy forever. Tools also keep their own,
// shorter limits (ssl's per-domain timeout).
const DefaultCallTimeout = 120 * time.Second

// Options configure a Server.
type Options struct {
	Version   string // tw's version, in every envelope
	MaxOutput int    // bytes per result; larger results are cut (see fit)
	Offline   bool   // hide tools that use the network
	// Audit receives one entry per tool call. The CLI fills in the user and
	// writes it to the audit log.
	Audit func(audit.Entry)
	// CallTimeout bounds each tool call; 0 means DefaultCallTimeout.
	CallTimeout time.Duration
	// Log receives debug details (a crashed tool's stack); nil discards them.
	Log *slog.Logger
}

// Server is an MCP server with Toolwright's tools.
type Server struct {
	mcp   *mcp.Server
	opts  Options
	names []string
}

// New creates a server with no tools yet.
func New(opts Options) *Server {
	impl := &mcp.Implementation{Name: "toolwright", Title: "Toolwright", Version: opts.Version}
	srv := mcp.NewServer(impl, &mcp.ServerOptions{
		Instructions: "Read-only tools that inspect this Debian/Ubuntu machine. Each result is " +
			"Toolwright's JSON envelope {tool, version, ok, data, warnings, error}. " +
			"Nothing here changes the system.",
	})
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = DefaultCallTimeout
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	s := &Server{mcp: srv, opts: opts}
	// Middleware wraps every incoming request, so it also sees calls the
	// SDK rejects before a tool runs (unknown option, wrong type, unknown
	// tool). Those are audited too, and come back as a tw envelope.
	srv.AddReceivingMiddleware(s.auditCalls)
	return s
}

// auditCalls is MCP middleware: a function that takes the next handler and
// returns a new handler that runs code around it.
func (s *Server) auditCalls(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, isCall := req.(*mcp.CallToolRequest)
		if method != "tools/call" || !isCall || call.Params == nil {
			return next(ctx, method, req)
		}
		name := call.Params.Name
		result, err := next(ctx, method, req)
		if err != nil {
			// Unknown tool or a protocol error: the SDK answers with a
			// JSON-RPC error; record the attempt.
			s.record(name, call.Params.Arguments, Result{Envelope: output.NewEnvelope(name, s.opts.Version, nil, nil,
				apperr.Usage("%s", err.Error()))})
			return result, err
		}
		res, ok := result.(*mcp.CallToolResult)
		if !ok {
			return result, nil
		}
		env, ours := envelopeOf(res)
		if !ours {
			// Rejected before the tool ran (input validation): answer with
			// a usage-error envelope like every other failure.
			msg := "invalid arguments"
			if len(res.Content) > 0 {
				if tc, ok := res.Content[0].(*mcp.TextContent); ok {
					msg = tc.Text
				}
			}
			// The SDK's message can quote the bad argument: redact it too.
			env = Result{Envelope: output.NewEnvelope(name, s.opts.Version, nil, nil, apperr.Usage("%s", redact.String(msg)))}
			res = toolResult(env)
		}
		s.record(name, call.Params.Arguments, env)
		return res, nil
	}
}

// envelopeOf decodes the envelope a tool handler put in the result.
func envelopeOf(res *mcp.CallToolResult) (Result, bool) {
	raw, ok := res.StructuredContent.(json.RawMessage)
	if !ok {
		return Result{}, false
	}
	var env Result
	if json.Unmarshal(raw, &env) != nil || env.Tool == "" {
		return Result{}, false
	}
	return env, true
}

// toolResult wraps an envelope as the MCP result: the JSON as text for
// every client, the same JSON as structured content for clients that read
// it, and isError so an agent notices a failed check.
func toolResult(env Result) *mcp.CallToolResult {
	body, err := json.Marshal(env)
	if err != nil {
		body = []byte(`{"ok":false,"error":{"code":"internal","message":"encoding result failed"}}`)
	}
	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: string(body)}},
		StructuredContent: json.RawMessage(body),
		IsError:           !env.OK,
	}
}

// Spec describes one tool.
type Spec struct {
	Name        string
	Description string
	Network     bool // uses the network: hidden with --offline
}

// Outcome is what a tool function returns: the same three things a CLI
// command hands to its renderer.
type Outcome struct {
	Data     any
	Warnings []string
	Err      error
}

// Result is the JSON an MCP client receives: the CLI's envelope, plus two
// fields that exist only here.
type Result struct {
	output.Envelope
	Truncated bool   `json:"truncated,omitempty"`
	Hint      string `json:"hint,omitempty"`
}

// readOnly marks every tool as read-only for clients that show it.
var readOnly = &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, DestructiveHint: boolPtr(false)}

func boolPtr(b bool) *bool { return &b }

// Add registers a tool whose input is decoded into In. The SDK derives the
// input schema from In's fields (json and jsonschema tags), so each tool
// declares exactly the options it accepts: nothing that writes, runs
// something or never ends.
//
// Add is a generic function: In is a type parameter, so one Add works for
// every input struct while keeping run's argument strongly typed.
func Add[In any](s *Server, spec Spec, run func(context.Context, In) Outcome) {
	if spec.Network && s.opts.Offline {
		return
	}
	s.names = append(s.names, spec.Name)
	annotations := *readOnly
	annotations.OpenWorldHint = boolPtr(spec.Network)
	tool := &mcp.Tool{Name: spec.Name, Description: spec.Description, Annotations: &annotations}

	handler := func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		res := s.call(ctx, spec.Name, func(ctx context.Context) Outcome { return run(ctx, in) })
		return toolResult(res), nil, nil
	}
	mcp.AddTool(s.mcp, tool, handler)
}

// call runs one tool and builds its result:
//
//   - with a deadline (Options.CallTimeout), so no call runs forever;
//   - redacted: every string in data, warnings and the error message goes
//     through redact (best-effort, see internal/redact), for every tool,
//     because output like a process command line can hold a password;
//   - cut to the output limit (fit), after redaction so the size is right.
//
// A panic inside a tool becomes an "internal" error result instead of
// killing the server: an agent may keep the session open for hours. The
// client and the audit log get only the panic value; the stack goes to the
// debug log, since it shows tw's internals and can hold argument values.
func (s *Server) call(ctx context.Context, name string, run func(context.Context) Outcome) (res Result) {
	ctx, cancel := context.WithTimeout(ctx, s.opts.CallTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			s.opts.Log.Debug("mcp tool crashed", "tool", name, "panic", r, "stack", string(debug.Stack()))
			err := apperr.New(apperr.CodeInternal, "tool %s crashed: %v", name, r)
			res = s.envelope(name, Outcome{Err: err})
		}
	}()
	out := run(ctx)
	if out.Err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		out.Data, out.Err = nil, apperr.New(apperr.CodeInternal,
			"tool %s did not finish within %s: narrow the query (a smaller path, fewer dirs or domains)",
			name, s.opts.CallTimeout)
	}
	return fit(s.envelope(name, out), s.opts.MaxOutput)
}

// envelope builds the redacted result for out.
func (s *Server) envelope(name string, out Outcome) Result {
	// The generic JSON form (maps, slices, strings) lets redact reach
	// every string, whatever struct the tool returned.
	data, err := toGeneric(out.Data)
	if err != nil {
		out.Err = apperr.New(apperr.CodeInternal, "tool %s returned data that cannot be encoded: %v", name, err)
		data = nil
	}
	var warnings []string
	if out.Warnings != nil {
		warnings, _ = redact.Value(out.Warnings).([]string)
	}
	env := output.NewEnvelope(name, s.opts.Version, redact.Value(data), warnings, out.Err)
	if env.Error != nil {
		env.Error.Message = redact.String(env.Error.Message)
	}
	return Result{Envelope: env}
}

// record sends the call to the audit hook.
func (s *Server) record(name string, rawArgs any, res Result) {
	if s.opts.Audit == nil {
		return
	}
	e := audit.Entry{Caller: "mcp", Tool: name, Action: "mcp." + name, Kind: "read", Result: "ok"}
	if !res.OK {
		e.Result = "error"
		if res.Error != nil {
			e.ErrorCode, e.Error = string(res.Error.Code), res.Error.Message
		}
	}
	e.Args = argsMap(rawArgs)
	s.opts.Audit(e)
}

// argsMap decodes the raw call arguments into a map for the audit log.
func argsMap(raw any) map[string]any {
	var b []byte
	switch v := raw.(type) {
	case nil:
		return nil
	case json.RawMessage:
		b = v
	default:
		var err error
		if b, err = json.Marshal(v); err != nil {
			return nil
		}
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || len(m) == 0 {
		return nil
	}
	return m
}

// Names returns the registered tool names, sorted.
func (s *Server) Names() []string {
	names := slices.Clone(s.names)
	slices.Sort(names)
	return names
}

// MCP returns the underlying SDK server (for tests with in-memory transports).
func (s *Server) MCP() *mcp.Server { return s.mcp }

// Serve speaks MCP over r and w (newline-delimited JSON-RPC, stdio style)
// until the client disconnects or ctx is cancelled.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	t := &mcp.IOTransport{Reader: io.NopCloser(r), Writer: nopWriteCloser{w}}
	err := s.mcp.Run(ctx, t)
	if ctx.Err() != nil {
		return nil // Ctrl-C or SIGTERM: a normal way to stop a server
	}
	return err
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
