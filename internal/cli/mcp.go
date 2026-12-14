package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/audit"
	"github.com/shariffcc/toolwright/internal/config"
	"github.com/shariffcc/toolwright/internal/mcpserver"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/boot"
	"github.com/shariffcc/toolwright/internal/tools/disk"
	"github.com/shariffcc/toolwright/internal/tools/env"
	"github.com/shariffcc/toolwright/internal/tools/ports"
	"github.com/shariffcc/toolwright/internal/tools/proc"
	"github.com/shariffcc/toolwright/internal/tools/ssl"
	"github.com/shariffcc/toolwright/internal/tools/sys"
	"github.com/shariffcc/toolwright/internal/version"
)

func newMCPCmd(a *app) *cobra.Command {
	var offline bool
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve read-only tools to AI agents over MCP (stdio)",
		Long: "Run a Model Context Protocol server on stdin/stdout so Claude Code and\n" +
			"other agents can inspect this machine with Toolwright's read-only tools.\n" +
			"Nothing it exposes kills, deletes, writes or runs anything. Each result is\n" +
			"the command's JSON envelope, cut to [mcp] max_output, and every call is\n" +
			"written to the audit log. It runs until the client disconnects.",
		Example: "  tw mcp install claude\n  claude mcp add toolwright -- tw mcp\n  tw mcp --offline",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := a.config()
			if err != nil {
				return err
			}
			srv := a.newMCPServer(cfg, offline)
			a.log.Debug("mcp: serving on stdio", "tools", srv.Names())
			return srv.Serve(cmd.Context(), a.stdin, a.stdout)
		},
	}
	cmd.Flags().BoolVar(&offline, "offline", false, "hide the tools that use the network (ssl, dns, http; net runs local-only)")
	cmd.AddCommand(newMCPInstallCmd(a))
	return cmd
}

// newMCPServer builds the server and registers exactly the read-only tools
// of PLAN.md §5.7 that exist so far. Each tool calls the same function as
// its CLI command. Its input lists the command's read-only options only:
// no --fetch (it runs git fetch and writes refs), no --file (it would read
// any file), nothing that deletes or never ends.
func (a *app) newMCPServer(cfg config.Config, offline bool) *mcpserver.Server {
	// Tools run on a copy of the app whose renderer writes nowhere: stdout
	// carries the JSON-RPC stream, and a stray spinner or note from a
	// shared helper must never land in it.
	quiet := *a
	quiet.out = output.New(output.Options{Mode: output.ModePlain, Stdout: io.Discard, Stderr: io.Discard, Quiet: true})
	t := &quiet

	srv := mcpserver.New(mcpserver.Options{
		Version:   version.Short(),
		MaxOutput: cfg.MCPMaxOutput(),
		Offline:   offline,
		Audit:     a.mcpAuditor(),
		Log:       a.log, // stderr, never stdout: a crashed tool's stack at debug level
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "sys",
		Description: "Snapshot of this machine: hostname, OS, kernel, uptime, CPU and load, memory, " +
			"swap, disks per mount, temperature and battery, with warnings such as \"swap disabled\".",
	}, func(ctx context.Context, _ struct{}) mcpserver.Outcome {
		snap, warnings, err := sys.Run(ctx, sys.SystemCollector{FS: t.fs})
		return mcpserver.Outcome{Data: snap, Warnings: warnings, Err: err}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "ports",
		Description: "Listening TCP/UDP sockets with process, PID, user and docker container. " +
			"Give port to see what holds one port. Other users' processes are only visible when tw runs as root.",
	}, func(ctx context.Context, in portsInput) mcpserver.Outcome {
		if in.Port < 0 || in.Port > 65535 {
			return mcpserver.Outcome{Err: apperr.Usage("port must be 1-65535")}
		}
		res, warnings, err := ports.List(ctx, t.portsDeps(), ports.Options{Port: in.Port, All: in.All})
		return mcpserver.Outcome{Data: res, Warnings: warnings, Err: err}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "disk",
		Description: "What uses disk space under a path (default: the home directory): the largest " +
			"directories and known space hogs (node_modules, caches, build output). Scan only, never deletes.",
	}, func(ctx context.Context, in diskInput) mcpserver.Outcome {
		top := in.Top
		if top == 0 {
			top = disk.DefaultTop
		}
		opts, err := t.diskOptions(in.Path, top, in.MinSize, in.OlderThan)
		if err != nil {
			return mcpserver.Outcome{Err: err}
		}
		rep, err := disk.Scan(ctx, t.diskDeps(), opts)
		return mcpserver.Outcome{Data: rep, Err: err}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "repos",
		Description: "Status of git repositories under the configured project roots (or the given dirs): " +
			"branch, dirty files, ahead/behind the last fetched upstream, stashes, last commit age. Offline: never fetches.",
	}, func(ctx context.Context, in reposInput) mcpserver.Outcome {
		dirs := make([]string, 0, len(in.Dirs))
		for _, d := range in.Dirs {
			real, err := t.inProjectRoots(cfg, d)
			if err != nil {
				return mcpserver.Outcome{Err: err}
			}
			dirs = append(dirs, real)
		}
		rep, err := t.scanRepos(ctx, dirs, reposFlags{dirty: in.Dirty, depth: in.Depth})
		return mcpserver.Outcome{Data: rep, Warnings: rep.Warnings, Err: err}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "env",
		Description: "Check a project's .env files against .env.example (missing, extra, empty keys), " +
			"whether they are git-ignored or tracked, and staged files for leaked secrets. Never shows values.",
	}, func(ctx context.Context, in envInput) mcpserver.Outcome {
		dir := in.Dir
		if dir == "" {
			dir = "."
		}
		real, err := t.inProjectRoots(cfg, dir)
		if err != nil {
			return mcpserver.Outcome{Err: err}
		}
		rep, err := env.Check(ctx, env.Deps{FS: t.fs, Runner: t.runner}, real)
		if err != nil {
			return mcpserver.Outcome{Err: err}
		}
		if in.Hook {
			rep = rep.ForHook()
		}
		return mcpserver.Outcome{Data: rep, Err: envCheckErr(rep)}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name:    "ssl",
		Network: true,
		Description: "Check TLS certificates of domains (default: [ssl] domains in the config): issuer, " +
			"expiry, days left, SANs, chain validity, TLS version. Fails when one expires within warn_days.",
	}, func(ctx context.Context, in sslInput) mcpserver.Outcome {
		domains := in.Domains
		if len(domains) == 0 {
			domains = cfg.SSL.Domains
		}
		if len(domains) == 0 {
			return mcpserver.Outcome{Err: apperr.Usage("no domains given and none in [ssl] domains")}
		}
		targets, err := ssl.ParseTargets(domains)
		if err != nil {
			return mcpserver.Outcome{Err: apperr.Usage("%s", err.Error())}
		}
		days := cfg.SSL.WarnDays
		if in.WarnDays != nil {
			if *in.WarnDays < 0 {
				return mcpserver.Outcome{Err: apperr.Usage("warn_days must be 0 or more")}
			}
			days = *in.WarnDays
		}
		timeout := ssl.DefaultTimeout
		if in.TimeoutSeconds > 0 {
			timeout = time.Duration(min(in.TimeoutSeconds, 60)) * time.Second
		}
		report := ssl.Check(ctx, ssl.Deps{}, targets, ssl.Options{WarnDays: days, Timeout: timeout})
		return mcpserver.Outcome{Data: report, Err: sslCheckErr(report)}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "boot",
		Description: "Why startup is slow: time of each boot phase (firmware, loader, kernel, userspace), " +
			"the slowest units (systemd-analyze blame) and the critical chain to the default target.",
	}, func(ctx context.Context, in bootInput) mcpserver.Outcome {
		top := in.Top
		if top == 0 {
			top = boot.DefaultTop
		}
		rep, warnings, err := t.bootReport(ctx, top)
		return mcpserver.Outcome{Data: rep, Warnings: warnings, Err: err}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "audit",
		Description: "tw's audit log: every destructive action (clean, kill, pull, ...) and every MCP tool " +
			"call, with time, caller (cli or mcp), tool, action, target, result and redacted arguments. Most recent last.",
	}, func(_ context.Context, in auditInput) mcpserver.Outcome {
		limit := in.Limit
		if limit == 0 {
			limit = audit.DefaultLimit
		}
		log, warnings, err := t.readAudit(auditFlags{since: in.Since, tool: in.Tool, caller: in.Caller, limit: limit})
		return mcpserver.Outcome{Data: log, Warnings: warnings, Err: err}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "proc",
		Description: "Top processes by CPU (measured over half a second; 100 = one full CPU) or memory: PID, user, " +
			"CPU%, RSS, MEM%, start time and command line. query filters by name and command line (fuzzy, best matches first).",
	}, func(ctx context.Context, in procInput) mcpserver.Outcome {
		f := procFlags{sort: in.Sort, top: in.Top, all: in.All}
		if f.sort == "" {
			f.sort = proc.SortCPU
		}
		if f.top == 0 {
			f.top = proc.DefaultTop
		}
		rep, err := t.procReport(ctx, in.Query, f)
		return mcpserver.Outcome{Data: rep, Err: err}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "service",
		Description: "systemd services that need attention: failed, waiting to restart, or restarted more than 3 times " +
			"(all: every service). With name: that service's state, restart count, memory and last 10 log lines. " +
			"user: the user's own services instead of the system's.",
	}, func(ctx context.Context, in serviceInput) mcpserver.Outcome {
		if in.Name != "" {
			det, warnings, err := t.serviceDetail(ctx, in.Name, in.User)
			if err == nil {
				err = serviceDetailCheckErr(det)
			}
			return mcpserver.Outcome{Data: det, Warnings: warnings, Err: err}
		}
		rep, warnings, err := t.serviceList(ctx, serviceFlags{user: in.User, all: in.All})
		if err == nil {
			err = serviceListCheckErr(rep)
		}
		return mcpserver.Outcome{Data: rep, Warnings: warnings, Err: err}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "cron",
		Description: "Every scheduled job: crontabs (the user's; every user's when run as root), /etc/crontab, " +
			"/etc/cron.d, the cron.daily-style folders and systemd timers, with the schedule in plain English, " +
			"the raw expression, the next run, command, user and source file:line.",
	}, func(ctx context.Context, _ struct{}) mcpserver.Outcome {
		rep, warnings := t.cronReport(ctx)
		return mcpserver.Outcome{Data: rep, Warnings: warnings}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "updates",
		Description: "Pending apt package updates from apt's simulation (never runs apt update; lists_updated says how " +
			"fresh apt's lists are): each package with installed and new version, origin suites and a security flag; " +
			"held packages, Ubuntu phased updates, removals, and whether a reboot is required.",
	}, func(ctx context.Context, _ struct{}) mcpserver.Outcome {
		rep, warnings, err := t.updatesReport(ctx)
		if err == nil {
			err = updatesCheckErr(rep)
		}
		return mcpserver.Outcome{Data: rep, Warnings: warnings, Err: err}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "docker",
		Description: "Local Docker containers (all, problems first: unhealthy, restarting, crashed or OOM-killed) with " +
			"health, restart count, exit code, published ports, CPU% (100 = one CPU) and memory for running ones and " +
			"log file size; image, volume and network counts, dangling and unused, and disk use by category.",
	}, func(ctx context.Context, _ struct{}) mcpserver.Outcome {
		rep, warnings, err := t.dockerReport(ctx)
		return mcpserver.Outcome{Data: rep, Warnings: warnings, Err: err}
	})

	// v1.2 tools, each in its own mcp_<name>.go.
	registerLogsTools(srv, t, cfg, offline)
	registerSSHTools(srv, t, cfg, offline)
	registerNetTools(srv, t, cfg, offline)
	registerSnapshotTools(srv, t, cfg, offline)

	return srv
}

// Tool inputs. Every field is optional (omitempty); the jsonschema tag is
// the description an agent sees.
type (
	auditInput struct {
		Since  string `json:"since,omitempty" jsonschema:"only entries newer than this, e.g. 1h, 1d, 2w"`
		Tool   string `json:"tool,omitempty" jsonschema:"only this tool, e.g. clean or ports"`
		Caller string `json:"caller,omitempty" jsonschema:"only entries from cli or mcp"`
		Limit  int    `json:"limit,omitempty" jsonschema:"at most this many of the most recent entries (default 50)"`
	}
	bootInput struct {
		Top int `json:"top,omitempty" jsonschema:"how many of the slowest units to show (default 10)"`
	}
	procInput struct {
		Query string `json:"query,omitempty" jsonschema:"filter by process name or command line (fuzzy)"`
		Sort  string `json:"sort,omitempty" jsonschema:"cpu (default) or mem"`
		Top   int    `json:"top,omitempty" jsonschema:"how many processes (default 15)"`
		All   bool   `json:"all,omitempty" jsonschema:"every matching process, no top limit"`
	}
	serviceInput struct {
		Name string `json:"name,omitempty" jsonschema:"one service, e.g. nginx.service; empty lists services"`
		User bool   `json:"user,omitempty" jsonschema:"the user's services (systemctl --user) instead of the system's"`
		All  bool   `json:"all,omitempty" jsonschema:"list every service, not only those with problems (ignored with name)"`
	}
	portsInput struct {
		Port int  `json:"port,omitempty" jsonschema:"only sockets on this port (1-65535)"`
		All  bool `json:"all,omitempty" jsonschema:"include established and other non-listening sockets"`
	}
	diskInput struct {
		Path      string `json:"path,omitempty" jsonschema:"directory to scan (default: home directory)"`
		Top       int    `json:"top,omitempty" jsonschema:"entries per list (default 10)"`
		MinSize   string `json:"min_size,omitempty" jsonschema:"hide entries smaller than this, e.g. 100M"`
		OlderThan string `json:"older_than,omitempty" jsonschema:"only space hogs unchanged for this long, e.g. 30d"`
	}
	reposInput struct {
		Dirs  []string `json:"dirs,omitempty" jsonschema:"directories to search (default: [general] project_roots)"`
		Dirty bool     `json:"dirty,omitempty" jsonschema:"only repos that need attention"`
		Depth int      `json:"depth,omitempty" jsonschema:"directory levels to search below each root (default 4)"`
	}
	envInput struct {
		Dir  string `json:"dir,omitempty" jsonschema:"project directory (default: tw's working directory)"`
		Hook bool   `json:"hook,omitempty" jsonschema:"pre-commit mode: fail only on secrets or tracked env files"`
	}
	sslInput struct {
		Domains        []string `json:"domains,omitempty" jsonschema:"domains, optionally host:port (default: [ssl] domains)"`
		WarnDays       *int     `json:"warn_days,omitempty" jsonschema:"fail when a certificate expires within this many days"`
		TimeoutSeconds int      `json:"timeout_seconds,omitempty" jsonschema:"connection timeout per domain, at most 60 (default 10)"`
	}
)

// inProjectRoots resolves dir (~, relative paths, symlinks) and accepts it
// only when it lies inside one of [general] project_roots. The repos and env
// tools run git there, and git reads the repo's own config, so an agent
// must not be able to point them at any folder on the machine.
func (a *app) inProjectRoots(cfg config.Config, dir string) (string, error) {
	abs, err := filepath.Abs(a.id.ExpandHome(dir))
	if err != nil {
		return "", apperr.Usage("%s: %v", dir, err)
	}
	// EvalSymlinks also proves the path exists; a symlink inside a root
	// that points outside it is judged by where it points.
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", apperr.Usage("%s: no such directory", dir)
	}
	for _, root := range cfg.General.ProjectRoots {
		r, err := filepath.EvalSymlinks(a.id.ExpandHome(root))
		if err != nil {
			continue // a configured root that does not exist holds nothing
		}
		// Rel works for any root, "/" included; ".." means outside.
		if rel, err := filepath.Rel(r, real); err == nil && rel != ".." &&
			!strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return real, nil
		}
	}
	return "", apperr.Usage("%s is outside [general] project_roots (%s); over MCP, repos and env only look inside them (add the folder with `tw config edit`)",
		dir, strings.Join(cfg.General.ProjectRoots, ", "))
}

// mcpAuditor writes each tool call to the user's audit log. A write failure
// is reported once on stderr (never stdout: that is the protocol stream).
func (a *app) mcpAuditor() func(audit.Entry) {
	w := a.auditWriter()
	if w == nil {
		return nil
	}
	// The SDK runs tool calls concurrently, so this func is called from
	// many goroutines: sync.Once makes "warn only the first time" safe.
	var warnOnce sync.Once
	return func(e audit.Entry) {
		e.User, e.Sudo = a.id.Username, a.id.SudoUser != ""
		if err := w.Write(e); err != nil {
			warnOnce.Do(func() { a.log.Warn("could not write audit log", "err", err) })
		}
	}
}

// mcpSetup is what `tw mcp install` prints.
type mcpSetup struct {
	Client  string          `json:"client"`
	Command string          `json:"command"` // the command that registers tw with the client
	Config  mcpClientConfig `json:"config"`  // the same, as JSON for other MCP clients
}

// mcpClientConfig is the "mcpServers" JSON most MCP clients read. Structs
// (not maps) keep the key order: command before args.
type mcpClientConfig struct {
	MCPServers map[string]mcpServerEntry `json:"mcpServers"`
}

type mcpServerEntry struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

func newMCPInstallCmd(a *app) *cobra.Command {
	var offline bool
	cmd := &cobra.Command{
		Use:   "install claude",
		Short: "Print how to add tw to Claude Code and other MCP clients",
		Long: "Print the command that registers tw's MCP server with Claude Code, and a\n" +
			"JSON snippet for other MCP clients. tw never edits their config files.",
		Example:   "  tw mcp install claude\n  tw mcp install claude --offline",
		Args:      usageArgs(cobra.ExactArgs(1)),
		ValidArgs: []string{"claude"},
		RunE: func(_ *cobra.Command, args []string) error {
			if args[0] != "claude" {
				return apperr.Usage("unknown client %q (supported: claude; other clients can use the JSON it prints)", args[0])
			}
			setup := mcpSetupFor(invokedAs(), offline)
			return a.emit(result{Data: setup, Human: func(r *output.Renderer) { renderMCPSetup(r, setup) }})
		},
	}
	cmd.Flags().BoolVar(&offline, "offline", false, "register the server with --offline (no network tools)")
	return cmd
}

// invokedAs is the name tw was started as: "toolwright" where that alias is
// installed instead of "tw", so the printed command works as is.
func invokedAs() string {
	if filepath.Base(os.Args[0]) == "toolwright" {
		return "toolwright"
	}
	return "tw"
}

func mcpSetupFor(bin string, offline bool) mcpSetup {
	args := []string{"mcp"}
	if offline {
		args = append(args, "--offline")
	}
	command := "claude mcp add toolwright -- " + bin
	for _, a := range args {
		command += " " + a
	}
	return mcpSetup{
		Client:  "claude",
		Command: command,
		Config: mcpClientConfig{MCPServers: map[string]mcpServerEntry{
			"toolwright": {Command: bin, Args: args},
		}},
	}
}

func renderMCPSetup(r *output.Renderer, s mcpSetup) {
	r.Line("Add Toolwright to Claude Code:")
	r.Blank()
	r.Line("  %s", s.Command)
	r.Blank()
	r.Line("Other MCP clients: add this to their JSON config:")
	r.Blank()
	snippet, _ := json.MarshalIndent(s.Config, "", "  ") // strings only: cannot fail
	r.Line("%s", snippet)
	r.Blank()
	r.Note("tw never edits these config files itself")
}
