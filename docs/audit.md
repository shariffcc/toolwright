# tw audit

What tw changed, and what AI agents asked it over MCP. Every destructive
action (`clean`, `ports kill`, `disk` delete, `repos pull`, `env hook
install`, ...) and every MCP tool call is appended to an audit log; this
command shows it.

```
tw audit [--since 1d] [--tool clean] [--caller cli|mcp] [--limit 50] [--json|--plain]
```

| Flag | Meaning |
|---|---|
| `--since` | only entries newer than this: `30m`, `12h`, `1d`, `2w` |
| `--tool` | only one tool, e.g. `clean` or `ports` |
| `--caller` | `cli` (you ran tw) or `mcp` (an AI agent did) |
| `--limit` | show the most recent N matches (default 50, `0` = all) |

**Where.** `~/.local/state/toolwright/audit.jsonl` (`$XDG_STATE_HOME` if
set; under `sudo`, the invoking user's file). At 10 MiB it is renamed to
`audit.jsonl.1` and a new file starts; the viewer reads both, oldest first.
Entries are never rewritten.

**Damaged lines** (a disk that filled up mid-write, a hand edit) are
skipped, and a warning says how many.

**What is stored.** Time, caller, tool, action ID, target, result (`done`,
`failed` or `skipped` for actions; `ok` or `error` for MCP calls), the error
code, the user and whether `sudo` was used. MCP calls also store their
arguments. Arguments, targets and errors are redacted before they are
written (known token formats, `password=…`, URL credentials and query
strings); redaction is best-effort.

## Example

```console
$ tw audit --since 1d
TIME                 CALLER  TOOL   ACTION                               RESULT                USER
2026-12-13 09:30:00  cli     clean  clean.apt-cache apt-get clean        done                  you (sudo)
2026-12-13 09:31:00  cli     ports  ports.kill.pid-4242 node (pid 4242)  failed                you
2026-12-13 09:32:00  mcp     ssl    mcp.ssl                              error (check_failed)  you
```

## JSON

`data` has `path`, `entries[]` (oldest first: time, caller, tool, action,
kind, target, result, error, error_code, user, sudo, args), `matched` (how
many matched before `--limit`) and `damaged`. Entries written by v1.0 have
no `args` or `error_code`.

## Exit codes

0 on success (also when the log is empty), 2 for a bad flag, 4 when the log
cannot be read.
