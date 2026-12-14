# tw mcp

Serve Toolwright's read-only tools to AI agents (Claude Code and any other
[MCP](https://modelcontextprotocol.io) client) over stdin/stdout. The agent
can then look at this machine (ports, disk, repos, certificates…) through
the same code the commands use, and nothing it can call changes anything.

```
tw mcp [--offline]
tw mcp install claude [--offline]
```

| Flag | Meaning |
|---|---|
| `--offline` | hide the tools that use the network (`ssl`, `dns`, `http`); `net` stays but runs local-only (no public IP, no latency) |

`tw mcp` is started by the MCP client, not by you. It reads JSON-RPC
requests on stdin and writes answers on stdout until the client disconnects
(or Ctrl-C). Log messages, if any, go to stderr.

## Setup

`tw mcp install claude` prints what to run. It never edits a config file
itself.

```console
$ tw mcp install claude
Add Toolwright to Claude Code:

  claude mcp add toolwright -- tw mcp

Other MCP clients: add this to their JSON config:

{
  "mcpServers": {
    "toolwright": {
      "command": "tw",
      "args": [
        "mcp"
      ]
    }
  }
}
```

Where only the `toolwright` name is installed (because another `tw` exists),
`toolwright mcp install claude` prints `toolwright` instead.

## Tools

| Tool | Same as | Input (all optional unless marked) |
|---|---|---|
| `sys` | `tw sys` | none |
| `ports` | `tw ports [port]` | `port`, `all` |
| `disk` | `tw disk [path]` (scan only) | `path`, `top`, `min_size`, `older_than` |
| `repos` | `tw repos [dir...]` (status only) | `dirs`, `dirty`, `depth` |
| `env` | `tw env [dir]` (check only) | `dir`, `hook` |
| `ssl` | `tw ssl <domain...>` (network) | `domains`, `warn_days`, `timeout_seconds` (at most 60) |
| `boot` | `tw boot` | `top` |
| `audit` | `tw audit` | `since`, `tool`, `caller`, `limit` |
| `proc` | `tw proc [query]` | `query`, `sort`, `top`, `all` |
| `service` | `tw service [name]` | `name`, `user`, `all` |
| `cron` | `tw cron` | none |
| `updates` | `tw updates` | none |
| `docker` | `tw docker` | none |
| `logs` | `tw logs <source...>` (no follow, at most 200 lines) | `sources` (required), `lines`, `grep`, `since`, `level`, `user` |
| `ssh` | `tw ssh` (never returns key material) | none |
| `net` | `tw net` (local-only with `--offline`) | `local`, `all` |
| `dns` | `tw dns <domain>` (network) | `domain` (required), `types`, `resolvers`, `strict` |
| `http` | `tw http <url>` (network) | `url` (required), `method` (`GET` or `HEAD`), `timeout_seconds` (at most 60) |
| `snapshot` | `tw snapshot list` / `diff` (never saves or removes) | `action` (`list`, the default, or `diff`), `a` and `b` (diff only: a file name, a name, or a unique prefix; `a` defaults to the latest snapshot, `b` to now) |

Each tool accepts only the options above. Options that write, run
something or never end are left out: `repos` has no `fetch` (it would run
`git fetch` and write refs), `ssl` has no `file` (it would read any file),
`logs` has no `follow` (it never ends), and `http` has no `insecure`.
An unknown option is refused with a `usage` error, not ignored.

**`repos` and `env` stay inside your project folders.** Both run git, and
git reads each repository's own `.git/config`. So over MCP, `dirs` and `dir`
must be inside `[general] project_roots` (symlinks are followed first);
anything else is a `usage` error that names the setting. tw always runs git
with `-c core.fsmonitor=false`, so a repository cannot make it start a
program that way. `git status` still applies a repository's own filters
(`filter.*.clean` in its config), exactly as when you run `git status`
yourself: only point tw at repositories you would run git in.

**`logs` reads only log folders.** A source is a systemd unit, or a file whose
real path (symlinks followed with `filepath.EvalSymlinks`) is under
`/var/log` or a folder in `[mcp] logs_allow`; anything else is a `usage`
error. At most 200 lines are returned.

**Private targets.** Over MCP, `http` refuses to connect to loopback,
link-local (including the cloud metadata address 169.254.169.254), private
(RFC 1918, IPv6 ULA fc00::/7) and unspecified addresses, and so do the
addresses given in `dns`'s `resolvers`. Set `[mcp] allow_private_targets =
true` to allow them. For `http` the check is made on each resolved address
right before connecting, redirects included, so a public name that resolves
to 127.0.0.1 is refused too. A refused target is a `usage` error. The
configured and system DNS resolvers are not restricted, and the CLI has no
such limit.

**Never exposed:** anything that kills, deletes, writes or runs: `ports
kill`, `clean`, `disk` delete, `repos pull`, `env hook install`, `config`,
`proc kill`, `repos prune`, `dupes`, `snapshot` save and `rm`,
`save`/`run`/`saved`, `share`, and `history` (it can hold secrets).

## Results

Every result is the command's `--json` envelope, as text and as structured
content. A failed check (e.g. an expiring certificate) is a result with
`ok: false` and the MCP `isError` flag set, so the agent sees it; `data` is
still there.

```json
{
  "tool": "ports",
  "version": "1.1.0",
  "ok": true,
  "data": { "sockets": [ { "proto": "tcp", "address": "0.0.0.0", "port": 22, "process": "sshd" } ] },
  "warnings": [],
  "error": null
}
```

**Output limit.** One result is at most `[mcp] max_output` (default `32K`,
see [config](config.md)). A larger result has its longest list cut from the
end until it fits, and gets two extra fields that only MCP results have:

```json
{
  "truncated": true,
  "hint": "result larger than the 32 KiB output limit: data.sockets cut from 812 to 240 items. Narrow the query (a filter, a smaller top or fewer paths) to see the rest."
}
```

**Redaction.** Before a result leaves tw, every string in it (data,
warnings, error message) is redacted, for every tool: known token formats
(AWS, GitHub, Slack, Google and Stripe keys, private keys) become
`[redacted]`; values after `password=`, `--password`, `token:`,
`Authorization:` or `Bearer` are masked while the name stays; URLs lose
their `user:password@` part, query string and fragment. A process started
as `app --password=hunter2` is shown as `app --password=[redacted]`.
Redaction is best-effort: it catches well-known formats, not every possible
secret.

**Limits.** A call that runs longer than 120 seconds stops with an
`internal` error asking for a narrower query.

## Audit log

Every tool call, including refused ones, is appended to
`~/.local/state/toolwright/audit.jsonl` with `"caller": "mcp"`, the tool, its
arguments, and `ok` or the error code:

```json
{"time":"2026-12-13T12:48:01Z","caller":"mcp","tool":"ports","action":"mcp.ports","kind":"read","target":"","result":"ok","user":"you","args":{"port":22}}
```

Argument values and the error message are redacted the same way as
results (see Redaction above); it is best-effort. At
10 MiB the log is renamed to `audit.jsonl.1` (replacing an older one) and a
new file starts; entries are never rewritten.

## Exit codes

| Code | When |
|---|---|
| 0 | the client disconnected, or Ctrl-C |
| 1 | the server could not start or the connection failed |
| 2 | an unknown client in `tw mcp install`, or extra arguments |

Errors inside a tool call never end the server: they are reported in that
call's result.
