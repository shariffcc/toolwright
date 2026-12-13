# Toolwright: Project Plan

> **All-in-one toolkit for Debian Linux.**
> One fast, offline-first CLI that bundles everyday system, network, dev and ops tools for Debian/Ubuntu, usable by humans and safely by AI agents.

- **Binary:** `tw` (plus a `toolwright` alias for systems where `tw` is already taken)
- **Repo:** `github.com/shariffcc/toolwright`
- **Language:** Go (single static binary, no runtime dependencies)
- **Target:** Debian 12+, Ubuntu 22.04+ (amd64 + arm64)
- **License:** MIT

---

## 1. Why this exists (product principles)

Toolwright only includes features that an AI chatbot **cannot** do well on its own:

1. **It sees the machine.** Ports, disk, processes, repos, logs, containers: live local state.
2. **It runs repeatedly and in the background.** Monitoring and alerts.
3. **It acts safely.** Cleanups and fixes with previews, confirmations and dry runs.
4. **It works with AI agents rather than competing with them.** Every command gives structured JSON output, and a built-in read-only MCP server lets agents inspect the machine safely.

Pure text tricks (base64, JWT decode, regex) are **out of scope** for core features.

### Non-negotiable rules
- **Offline-first:** no command needs the internet unless its purpose is network-related.
- **No telemetry, ever.**
- **Safe by default:** every destructive action shows a preview, asks for confirmation, and supports `--dry-run` and `--yes`.
- **Fast:** cold start under 50 ms, and no command blocks without a spinner or progress bar.
- **Consistent UX:** same flags, colors, table style and exit codes everywhere.

---

## 2. Tech stack

| Concern | Choice |
|---|---|
| CLI framework | `spf13/cobra` |
| Config | `pelletier/go-toml/v2` into a typed struct, TOML at `~/.config/toolwright/config.toml` (no viper: it lowercases keys and is heavy for one file) |
| Styling/tables | `charmbracelet/lipgloss`, `charmbracelet/lipgloss/table` |
| Interactive UI | `charmbracelet/bubbletea`, `charmbracelet/huh` (forms/confirm) |
| System info | `shirou/gopsutil/v4` |
| Git | shell out to `git` (simpler, respects user config) |
| Docker | Docker Engine API via unix socket using stdlib `net/http` (small internal client; `docker/docker/client` is too large for binary size and cold start) |
| MCP | `mark3labs/mcp-go` |
| Logging | `log/slog` |
| Testing | std `testing`, `stretchr/testify`, golden files |
| Terminal / concurrency | `golang.org/x/term` (TTY detection), `golang.org/x/sync/errgroup` |
| Docs generation | `spf13/cobra/doc` (man pages), run from `cmd/gendocs` as a goreleaser before-hook |
| Lint | `golangci-lint` (run via its Docker image) |
| Release | `goreleaser` + `nfpm` (produces `.deb`; run via its Docker image) |

Keep dependencies minimal. Prefer the standard library when it is enough. The Go toolchain version is pinned in `go.mod` (`toolchain` directive, `GOTOOLCHAIN=auto`).

---

## 3. Repository layout

```
toolwright/
├── cmd/tw/main.go              # entrypoint
├── cmd/gendocs/main.go         # generates man pages + completions (release before-hook)
├── internal/
│   ├── cli/                    # cobra root + one file per command group
│   │   ├── root.go
│   │   ├── ports.go
│   │   ├── disk.go
│   │   └── ...
│   ├── tools/                  # pure logic, one package per tool, NO cobra/UI imports
│   │   ├── ports/
│   │   ├── disk/
│   │   ├── clean/
│   │   ├── sys/
│   │   ├── repos/
│   │   ├── envcheck/
│   │   ├── ssl/
│   │   └── ...
│   ├── output/                 # renderer: table | json | plain; colors; NO_COLOR support
│   ├── confirm/                # shared preview → confirm → execute flow
│   ├── config/
│   ├── dockerx/                # minimal Docker Engine API client over the unix socket
│   ├── units/                  # parse/format sizes ("100M") and durations ("30d")
│   ├── notify/                 # telegram, desktop (notify-send)
│   ├── mcpserver/
│   └── audit/                  # append-only JSONL writer (v1.0); `tw audit` viewer in v1.1
├── packaging/
│   ├── nfpm.yaml
│   ├── completions/            # generated bash/zsh/fish
│   └── man/                    # generated man pages
├── scripts/install.sh
├── docs/                       # one markdown page per command
├── testdata/
├── .goreleaser.yaml
├── .golangci.yml
├── Makefile
└── README.md
```

**Key rule:** `internal/tools/*` returns plain Go structs. `internal/cli` calls tools and hands the results to `internal/output`. The MCP server calls the same tools. Logic is never duplicated.

---

## 4. Global CLI conventions

### Global flags
| Flag | Meaning |
|---|---|
| `--json` | machine-readable JSON to stdout (no colors, no spinners) |
| `--plain` | no colors/box drawing (for piping) |
| `--dry-run` | show what would happen, change nothing |
| `-y, --yes` | skip confirmations (still prints the plan) |
| `-q, --quiet` | errors only |
| `-v, --verbose` | debug logs to stderr |
| `--config <path>` | alternate config file |

- Respect `NO_COLOR` and non-TTY stdout (auto-switch to plain).
- Human messages go to **stderr**, data goes to **stdout**.

### JSON envelope (every command)
```json
{
  "tool": "ports",
  "version": "1.0.0",
  "ok": true,
  "data": { },
  "warnings": [],
  "error": null
}
```

On failure `ok` is `false` and `error` is an object, never a bare string:
```json
"error": { "code": "permission_denied", "message": "reading /proc/1/fd: permission denied (try sudo)" }
```
`code` is a stable snake_case identifier (`usage`, `check_failed`, `permission_denied`, `aborted`, `confirmation_required`, `not_found`, `internal`) that maps to exactly one of the exit codes below (`not_found` and `internal` both exit 1). For destructive commands run with `--dry-run`, `data` holds the plan (see below).

### Exit codes
| Code | Meaning |
|---|---|
| 0 | success |
| 1 | general error (`internal`), or the target does not exist (`not_found`, e.g. `tw ports kill` on an unused port) |
| 2 | bad usage / invalid args |
| 3 | check failed (e.g. SSL expiring, env keys missing): useful in CI |
| 4 | permission denied (suggest `sudo`) |
| 5 | user aborted at confirmation, or confirmation needed but not possible (non-interactive without `--yes`) |

Only commands whose purpose is a check (`ssl`, `env`) exit 3. Informational warnings (e.g. `tw sys` flagging "swap disabled") go into `warnings` and still exit 0.

### Destructive-action flow (`internal/confirm`)
1. Build a **plan** (list of actions + estimated impact, e.g. "frees 3.2 GB").
2. Render the plan.
3. If `--dry-run`: stop and exit 0.
4. If not `--yes`: interactive confirm (multi-select where it makes sense).
5. Execute, report per-item result, write to audit log.

**Non-interactive rule:** if confirmation is needed (no `--yes`) but stdin is not a TTY or `--json` is set, never prompt and never hang: refuse with exit 5, error code `confirmation_required`, and the message "re-run with --yes to proceed (or --dry-run to preview)".

**Plan as JSON:** the `Plan` struct is JSON-serializable and every action has a **stable ID** (derived from tool + action kind + target, e.g. `clean.apt-cache`, `ports.kill.pid-1234`), so the same plan can be rendered, diffed, audited, and later handed to the MCP plan-token flow (v1.1+) unchanged.

**v1.0 actions that go through confirm** (each has a test proving `--dry-run` changes nothing): `ports kill` (refuses PID 1, kernel threads and `tw` itself), `disk` interactive delete, `clean`, `repos pull`, `env hook install` (never overwrites an existing hook), and `config init` when a config file already exists.

**Running under sudo:** when `SUDO_USER` is set, user-scope paths (`$HOME`, caches, `node_modules` roots, and the config file location) resolve to that user's home, not `/root`.

---

## 5. Command specification

Status legend: **v1.0** = MVP, **v1.1**, **v1.2**, **later**.

### 5.1 System (`tw sys`, `tw ports`, `tw disk`, `tw clean`, `tw cron`)

**`tw sys`** · v1.0
Snapshot of hostname, OS, kernel, uptime, CPU model + usage, load average, RAM/swap, disk per mount, temperature (if available), and battery (if laptop). It also flags issues, e.g. "swap disabled", "root disk 92%". These are informational warnings: exit code stays 0.

**`tw ports [port]`** · v1.0
List listening TCP/UDP ports with protocol, address, port, PID, process name, user, and container name (if docker).
- `tw ports 3000`: show what holds port 3000
- `tw ports kill 3000`: confirm, then send SIGTERM (`--force` sends SIGKILL)
- `--all` includes established connections

**`tw disk [path]`** · v1.0
Shows what is eating space. It summarizes the largest dirs under a path (default `$HOME`) and detects known space hogs:
- `node_modules`, `.next`, `.nuxt`, `dist`, `target`, `__pycache__`, `.venv`
- `~/.cache`, `~/.npm`, `~/.pnpm-store`, `~/.yarn`, `~/.cache/go-build`
- docker images/volumes/build cache, journal logs, apt cache, old snaps
- `--top N`, `--min-size 100M`, `--older-than 30d`
- Interactive mode (TTY): multi-select items, then delete through the confirm flow.
- **Deletes filesystem directories only.** System categories (docker, journal logs, apt cache, old snaps) are reported with their size and a hint pointing to `tw clean --only <category>`; there is exactly one delete path per thing.
- **Scan rules:** stays on one filesystem (never crosses mount points), never follows symlinks, counts allocated size like `du` (blocks × 512) with hard-linked files counted once, scans directories in parallel with a bounded worker pool, and shows a spinner on stderr (TTY only).

**`tw clean`** · v1.0
One-shot safe cleanup with an itemized preview and estimated freed space:
- apt cache (`apt-get clean`), orphaned packages (`autoremove` preview)
- journald vacuum (configurable, default keep 7 days)
- old kernels: delegated to apt's own autoremove logic (previewed with `apt-get -s autoremove`), so apt's rules protect the running and newest kernels; Toolwright never picks kernels itself
- docker: dangling images and stopped containers, removed one by one by the IDs shown in the preview (each re-checked just before removal; never through Docker's prune endpoints). Build cache and unused volumes have no per-item removal outside prune, so they are reported with a hint, never removed.
- `node_modules` not touched in N days (default 30) under configured project roots
- user caches (npm/pnpm/yarn/go/pip)
- Flags: `--only apt,docker`, `--skip kernels`, `--older-than 30d`
- Needs root for system items: detect this and tell the user exactly which items need `sudo`.
- Under `sudo`, user-scope items (caches, `node_modules`) resolve to `SUDO_USER`'s home.

**`tw cron`** · v1.1
Lists all scheduled jobs in plain English: user crontab, `/etc/crontab`, `/etc/cron.d/*`, and systemd timers. Columns: schedule (human readable, e.g. "Every Monday at 02:00"), next run, command, source.

**`tw proc`** · v1.1
Top processes by CPU/RAM with fuzzy find; `tw proc kill <name|pid>` goes through confirm.

### 5.2 Network (`tw net`, `tw dns`, `tw ssl`, `tw http`, `tw share`)

**`tw net`** · v1.1
Local IPs per interface, default gateway, DNS servers, public IPv4/IPv6 (via a configurable endpoint), and latency to 1.1.1.1 and 8.8.8.8.
- `tw net speed`: download/upload test (configurable server)

**`tw dns <domain>`** · v1.1
Queries A/AAAA/CNAME/MX/TXT/NS against ~10 public resolvers (Cloudflare, Google, Quad9, OpenDNS, …) and shows whether the answers agree. Useful for checking propagation after a DNS change.

**`tw ssl <domain...>`** · v1.0
For each domain: issuer, valid from/to, days left, SANs, chain validity, TLS version.
- Reads domains from args, `--file domains.txt`, or the config list.
- Exit code 3 if any certificate has fewer than `--warn-days` (default 14) days left.

**`tw http <url>`** · v1.1
Status, timing breakdown (DNS / connect / TLS / TTFB / total), redirects chain, key headers, and security headers check (HSTS, CSP, X-Frame-Options…).

**`tw share <file|dir>`** · v1.1
Temporary LAN HTTP share. Prints the URL and an **ASCII QR code** so a phone can scan it and download. Directories are zipped on the fly. Options: `--expire 10m`, `--once`, and an optional `--pin`.
- `tw share --receive`: phone uploads to the PC through a simple web form.

### 5.3 Developer workflow (`tw repos`, `tw env`, `tw deps`, `tw db`, `tw mock`, `tw watch`)

**`tw repos [dir]`** · v1.0
Scans for git repos (default: configured project roots). Per repo: branch, dirty files count, ahead/behind, unpushed commits, stash count, last commit age.
- `--dirty` shows only repos needing attention
- **Offline by default:** ahead/behind is computed against the last fetched remote state; `--fetch` opts in to `git fetch` first.
- `tw repos pull`: fast-forward pull all clean repos (confirm)

**`tw env [dir]`** · v1.0
- Compares `.env` with `.env.example` (and `.env.*` variants): missing keys, extra keys, empty values
- **Secret leak check:** warns if `.env*` files are not git-ignored or are already tracked by git
- Scans staged files for common secret patterns (AWS keys, private keys, tokens)
- `tw env hook install`: adds a pre-commit hook that runs this check in hook mode (`tw env --hook`): only secrets or a tracked/staged env file block the commit; `.env`/`.env.example` drift is a warning. The hook file is created with `O_EXCL`.
- Exit code 3 on problems (CI-friendly)

**`tw deps [dir]`** · v1.2
Across all projects under a root: outdated and vulnerable dependencies for npm/pnpm/yarn and Go modules (uses each ecosystem's own audit tooling when installed), summarized in one table.

**`tw db backup|restore|list`** · v1.2
PostgreSQL (`pg_dump`/`pg_restore`) and MongoDB (`mongodump`/`mongorestore`), with named profiles from config, gzip, timestamped files, and retention (keep last N / N days). Restore always goes through confirm and shows the target DB clearly.

**`tw mock <file.json>`** · v1.2
Instant REST mock server from a JSON file (top-level keys become resources: GET list/one, POST, PUT, PATCH, DELETE, in-memory). `--port`, `--delay 200ms`, `--cors`.

**`tw watch "<cmd>"`** · v1.2
Re-run a command when files change. `--path`, `--ext go,ts`, `--debounce 300ms`, clear screen between runs.

### 5.4 Server & ops (`tw harden`, `tw service`, `tw logs`, `tw docker`)

**`tw harden`** · v1.2
Interactive checklist for a fresh Debian/Ubuntu server. Each step is detected first (skipped if already done), then shown in the confirm flow:
- create non-root sudo user, install SSH key, disable password + root SSH login
- ufw with sane defaults (allow SSH/80/443), fail2ban
- swap file if none, timezone, unattended-upgrades
- optional: docker install
- `tw harden --check`: audit only, prints a score and what is missing

**`tw service create <name>`** · v1.2
Generates a systemd unit for an app (Node/Go/any command): working dir, env file, user, restart policy, then enables and starts it. Also `tw service status|logs|restart <name>`.

**`tw logs <file|unit...>`** · v1.1
Tail several log files and/or journald units together, with prefix colors per source, `--grep`, `--level error`, and `--since 1h`.

**`tw docker`** · v1.1
Overview of containers (status, ports, CPU/RAM), images, volumes, networks, and disk usage per category. Highlights unhealthy/restarting containers.

### 5.5 Background monitor (`tw monitor`) · v1.2

A daemon (installable as a systemd user or system service via `tw monitor install`) that runs checks on an interval and sends alerts:
- site down / slow (HTTP checks from config)
- disk usage over threshold
- SSL expiring within N days
- container unhealthy / restarting
- high load sustained over N minutes

Notifiers: **Telegram bot**, **desktop** (`notify-send`), **webhook** (generic JSON POST). Alerts are de-duplicated (no spam) and a recovery notice is sent when the problem clears.
- `tw monitor test`: sends a test alert to every configured notifier
- `tw monitor status`: last results of every check

### 5.6 Personal productivity · v1.1

**`tw save <name> "<command>"` / `tw run <name> [args]` / `tw saved`**
Bookmark long commands with placeholders, e.g. `tw save deploy "ssh {host} 'cd app && git pull'"`, then `tw run deploy host=prod`. Stored in `~/.config/toolwright/commands.toml`.

**`tw history [query]`**
Fuzzy search through bash/zsh history, deduplicated; selecting an entry prints it or copies it to the clipboard.

### 5.7 AI agent layer (the differentiator)

**`--json` everywhere** · v1.0 (required for every command from day one)

**`tw mcp`** · v1.1
Runs an MCP server over stdio so Claude Code and other agents can use Toolwright.
- **Read-only by default:** exposes `sys`, `ports`, `disk` (scan only), `repos`, `env` (check only), `ssl`, `dns`, `http`, `docker` (inspect), `logs` (bounded tail), `cron`.
- Destructive tools are exposed only with `tw mcp --allow-write`, and even then they require `dry_run=true` first and return a plan token that must be passed back to execute.
- Output size limits per tool so an agent cannot flood its context window.
- `tw mcp install claude`: prints or writes the config snippet for Claude Code.

**`tw audit`** · v1.1
Append-only log (`~/.local/state/toolwright/audit.jsonl`) of every destructive action and every MCP tool call: time, caller (cli/mcp), tool, args, result. `tw audit --since 1d`.

### 5.8 Meta commands · v1.0
- `tw version`
- `tw doctor`: checks the environment (git, docker socket access, sudo, optional tools) and suggests fixes
- `tw completion bash|zsh|fish`
- `tw config init|edit|path|show`
- `tw update` · v1.1: checks GitHub releases (only when the user explicitly runs it)

---

## 6. Configuration

`~/.config/toolwright/config.toml` (created by `tw config init`):

```toml
[general]
project_roots = ["~/projects", "/mnt/Media/code"]
color = "auto"            # auto | always | never

[clean]
node_modules_older_than = "30d"
journal_keep = "7d"

[ssl]
domains = ["example.com", "api.example.com"]
warn_days = 14

[monitor]
interval = "1m"

[[monitor.http]]
name = "main site"
url = "https://example.com"
timeout = "10s"

[monitor.disk]
threshold_percent = 90

[notify.telegram]
bot_token_env = "TW_TELEGRAM_TOKEN"   # secrets come from env vars, never stored in plain text
chat_id = "123456"

[[db.profiles]]
name = "local-pg"
type = "postgres"
url_env = "TW_PG_LOCAL_URL"
keep_last = 7
```

Secrets are referenced by **env var name**, never stored directly.

---

## 7. Packaging & distribution

1. **goreleaser** builds `linux/amd64` and `linux/arm64`, generates completions and man pages, and produces:
   - `.deb` packages via nfpm (installs `/usr/bin/tw`, `/usr/bin/toolwright` symlink, completions, man pages)
   - `.tar.gz` archives + checksums + SBOM
2. **APT repository** hosted on GitHub Pages (signed with a GPG key):
   ```bash
   curl -fsSL https://shariffcc.github.io/toolwright/key.gpg | sudo gpg --dearmor -o /usr/share/keyrings/toolwright.gpg
   echo "deb [signed-by=/usr/share/keyrings/toolwright.gpg] https://shariffcc.github.io/toolwright stable main" | sudo tee /etc/apt/sources.list.d/toolwright.list
   sudo apt update && sudo apt install toolwright
   ```
3. **One-line installer** `scripts/install.sh`: detects arch, downloads the `.deb`, verifies the checksum, installs it. If `/usr/bin/tw` already exists and is not ours, it installs only `toolwright` and prints a notice.
4. `go install github.com/shariffcc/toolwright/cmd/tw@latest` for Go users.

The `.deb` must not declare a conflict with anything. Check at build time that `tw` is not shipped by any Debian/Ubuntu package.

---

## 8. Quality

- **Unit tests** for every `internal/tools/*` package (aim for ≥ 70% coverage there). Abstract the filesystem/exec layer behind small interfaces so tests don't touch the real system.
- **Golden-file tests** for table and JSON output.
- **Integration tests** in Docker (`debian:12`, `ubuntu:24.04`) run in CI for `sys`, `ports`, `disk`, `clean --dry-run`, `repos`, `env`.
- **CI (GitHub Actions):** lint → test → build → integration on PRs; goreleaser on tags.
- `tw clean` and every other destructive command must have a test proving `--dry-run` changes nothing.

---

## 9. Roadmap & acceptance criteria

### v1.0 (MVP)
Commands: `sys`, `ports` (+kill), `disk`, `clean`, `repos`, `env`, `ssl`, `version`, `doctor`, `completion`, `config`.

Done when:
- [x] Every command supports `--json` with the shared envelope and documented exit codes
- [x] Destructive commands use the shared confirm flow with `--dry-run` / `--yes`
- [x] `.deb` installs cleanly on fresh Debian 12 and Ubuntu 24.04 containers; `tw` and `toolwright` both work
- [x] README with install instructions and a text output example per command (VHS GIFs later), plus `docs/<command>.md` for each
- [ ] CI green; tagged release `v1.0.0` published with `.deb` assets

### v1.1
`net`, `dns`, `http`, `share`, `cron`, `proc`, `logs`, `docker`, `save/run/saved`, `history`, `mcp` (read-only), `audit` (viewer; the JSONL writer ships in v1.0), `update`, APT repo live.

### v1.2
`monitor` (+Telegram/desktop/webhook), `harden`, `service`, `db`, `deps`, `mock`, `watch`, `mcp --allow-write` with the plan-token flow.

### Later (ideas)
`tw tunnel` (expose a local port through the user's own server), `tw backup` (restic-style folder backups), plugin system (`tw-<name>` executables on PATH, git-style), TUI dashboard (`tw top`).
