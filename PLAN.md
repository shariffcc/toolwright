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
- **Fast:** tw's own cold start under 50 ms (measured as `tw version`, plus package init with `GODEBUG=inittrace=1`), and no command blocks without a spinner or progress bar. A command's deliberate work is not startup: `tw sys` samples CPU for 250 ms by design.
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
| MCP | official Go SDK `modelcontextprotocol/go-sdk` (exact version pinned). Chosen over `mark3labs/mcp-go` because Go runs every linked package's init on every command: mcp-go's JSON-schema dependency costs ~3.9 ms per run, go-sdk ~0.8 ms. go-sdk adds more binary size: measured in `tw`, 10,989,728 → 12,927,136 bytes (+1.94 MB; a bare test binary suggested ~4 MB vs mcp-go's ~1.7 MB, but tw already links much of what it uses), which the release notes record |
| QR code (`tw share`) | `rsc.io/qr` (no dependencies), rendered with half-block characters |
| Cron schedules | in-house parser (no dependency) |
| DNS (`tw dns`) | `golang.org/x/net/dns/dnsmessage`: needs the rcode (NXDOMAIN vs SERVFAIL vs timeout) and TTLs, and must never read `/etc/hosts`. Always queries the FQDN with a trailing dot, over UDP with a TCP fallback when the answer is truncated |
| Clipboard (`tw history --copy`) | shell out to `wl-copy`, `xclip` or `xsel` (no dependency) |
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
│   │   ├── ports/  disk/  clean/  sys/  repos/  env/  ssl/  doctor/      (v1.0)
│   │   ├── proc/  docker/  cron/  service/  updates/  boot/  audit/       (v1.1)
│   │   ├── logs/  net/  dns/  http/  ssh/  saved/  history/  release/     (v1.2)
│   │   ├── share/  dupes/  snapshot/                                     (v1.3)
│   │   └── ...
│   ├── systemd/                # v1.1: systemctl / journalctl / systemd-analyze wrappers, shared by service, boot, logs, cron, snapshot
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
├── scripts/build-apt-repo.sh   # v1.3: builds the signed APT repo from release assets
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
`code` is a stable snake_case identifier (`usage`, `check_failed`, `permission_denied`, `aborted`, `confirmation_required`, `not_found`, `internal`; v1.1 adds `network_unavailable`) that maps to exactly one of the exit codes below (`not_found`, `internal` and `network_unavailable` exit 1). `network_unavailable` is used by the v1.1 network commands (`net`, `dns`, `http`, `version --check`) when the network cannot be reached at all; v1.0 commands keep their current codes. For destructive commands run with `--dry-run`, `data` holds the plan (see below).

### Exit codes
| Code | Meaning |
|---|---|
| 0 | success |
| 1 | general error (`internal`), or the target does not exist (`not_found`, e.g. `tw ports kill` on an unused port) |
| 2 | bad usage / invalid args |
| 3 | check failed (e.g. SSL expiring, env keys missing): useful in CI |
| 4 | permission denied (suggest `sudo`) |
| 5 | user aborted at confirmation, or confirmation needed but not possible (non-interactive without `--yes`) |

Only commands whose purpose is a check exit 3, and only for the condition listed:

| Command | Exits 3 when |
|---|---|
| `ssl` | a certificate has fewer than `--warn-days` days left |
| `env` | any problem (with `--hook`: only leaks) |
| `service` · v1.1 | a unit in the scope shown has failed (system units by default, user units only with `--user`) |
| `updates` · v1.1 | security updates are pending or `/run/reboot-required` exists |
| `dns` · v1.2 | resolvers that answered disagree on whether a record exists, or on NS/MX/TXT/CNAME; A/AAAA differences only with `--strict` (a resolver that fails is a warning) |
| `http` · v1.2 | the final status is ≥ 400 or the request failed |
| `ssh` · v1.2 | `~/.ssh` or a private key has unsafe permissions (a key without passphrase is a warning) |
| `snapshot diff --check` · v1.3 | anything changed |

Informational warnings (e.g. `tw sys` flagging "swap disabled") go into `warnings` and still exit 0.

**`tw run` exception (v1.2):** `tw run` exits with the saved command's own exit status.

### Stability (since v1.0.0)
JSON field names, error codes, exit codes, command names and flags are a public API. Every v1.x release only adds: new fields, new codes, new flags. Renaming or removing anything waits for v2.

### Missing system pieces
Commands built on systemd, journald, docker or apt check that the piece is there. When it is missing (containers, WSL, non-Debian systems) they skip that part with a warning and exit 0, never with a stack trace or a hang.

### Destructive-action flow (`internal/confirm`)
1. Build a **plan** (list of actions + estimated impact, e.g. "frees 3.2 GB").
2. Render the plan.
3. If `--dry-run`: stop and exit 0.
4. If not `--yes`: interactive confirm (multi-select where it makes sense).
5. Execute, report per-item result, write to audit log.

**Non-interactive rule:** if confirmation is needed (no `--yes`) but stdin is not a TTY or `--json` is set, never prompt and never hang: refuse with exit 5, error code `confirmation_required`, and the message "re-run with --yes to proceed (or --dry-run to preview)".

**Plan as JSON:** the `Plan` struct is JSON-serializable and every action has a **stable ID** (derived from tool + action kind + target, e.g. `clean.apt-cache`, `ports.kill.pid-1234`), so the same plan can be rendered, diffed, audited, and later handed to the MCP plan-token flow (v1.4) unchanged.

**Opt-in actions:** an action marked `opt_in` (e.g. a kernel metapackage in `clean`, a duplicate file in `dupes`) starts unselected in the interactive picker and runs only if the user picks it there. `--yes` and a yes/no prompt never run it.

**v1.0 actions that go through confirm** (each has a test proving `--dry-run` changes nothing): `ports kill` (refuses PID 1, kernel threads and `tw` itself), `disk` interactive delete, `clean`, `repos pull`, `env hook install` (never overwrites an existing hook), and `config init` when a config file already exists.

**Later releases add** (same rule, same test): `save` when it would replace an existing name and `saved rm` (v1.2); `proc kill`, `repos prune`, `dupes` delete, the new `clean` categories and `snapshot rm` (v1.3). Files these create (`share --receive` uploads, snapshots, `commands.toml`) are written with `CreateExclusive` or an atomic rename, never by truncating an existing file.

**Running under sudo:** when `SUDO_USER` is set, user-scope paths (`$HOME`, caches, `node_modules` roots, and the config file location) resolve to that user's home, not `/root`.

---

## 5. Command specification

Status legend: **v1.0** = MVP, **v1.1**, **v1.2**, **v1.3**, **v1.4**, **later**.

### 5.1 System (`tw sys`, `tw ports`, `tw disk`, `tw clean`, `tw cron`, `tw proc`, `tw updates`, `tw boot`, `tw dupes`, `tw snapshot`, `tw top`)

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
- user caches (npm/pnpm/yarn/go/pip; v1.3 adds `~/.cache/thumbnails` to the `caches` category, listed in the v1.3 release notes because `tw clean --yes` then removes it too)
- kernel metapackages that apt would autoremove (e.g. `linux-generic-hwe-24.04`) are separate **opt-in** actions with the warning "removing this stops kernel updates"
- v1.3, category `trash`: items in the user's Trash (`~/.local/share/Trash`) whose `DeletionDate` is older than `[clean] trash_older_than` (default 30d). Each item is one action (the file or folder plus its `.trashinfo`), re-checked before removal. `trash` is **not a default category**: it runs only when named in `--only trash`, so an existing `tw clean --yes` (e.g. in a cron job) never starts emptying the Trash.
- v1.3, flatpak: unused runtimes are **reported** with the hint `flatpak uninstall --unused`, unless a read-only command lists exactly which refs would go; then each ref is its own action. Never `--unused` itself (same rule as docker prune).
- Not cleaned, by design: `~/Downloads` (user files; use `tw dupes` or `tw disk`) and docker container logs (live, root-owned; `tw docker` reports their size).
- Flags: `--only apt,docker`, `--skip kernels`, `--older-than 30d`
- Needs root for system items: detect this and tell the user exactly which items need `sudo`.
- Under `sudo`, user-scope items (caches, `node_modules`) resolve to `SUDO_USER`'s home.

**`tw cron`** · v1.1
Lists all scheduled jobs in plain English.
- Sources: the current user's crontab (`crontab -l`), `/etc/crontab`, `/etc/cron.d/*`, the `/etc/cron.{hourly,daily,weekly,monthly}` folders, and systemd timers: the system's and the user's own (`systemctl --user list-timers`; under sudo, `SUDO_USER`'s), always both, not behind a flag. Other users' crontabs only when root; otherwise a warning says so.
- Columns: schedule in plain English ("Every Monday at 02:00", "Every 5 minutes"), next run, command, user, source (`file:line` or timer unit). `--json` also has the raw expression.
- Next run for cron lines is computed by tw with a small in-house parser: 5 fields, lists, ranges, steps, month and day names, `@daily`-style macros, and the day-of-month/day-of-week OR rule as Debian's cron applies it (OR only when neither field starts with `*`, so `*/2` still counts as "any"). For timers, systemd's own next-elapse time is used. No new dependency.
- Daylight saving time follows Debian cron's rules (cron(8), "Daylight Saving Time"), with a test for each transition. Debian's and Ubuntu's cron (3.0pl1, checked on Debian 12, Ubuntu 22.04 and 24.04) does not support `CRON_TZ` or per-user time zones, so a crontab that sets `CRON_TZ` gets a warning and its lines are computed in system local time.
- `crontab -l` with no crontab exits 1 with "no crontab for <user>": that means no jobs, not an error.
- The `/etc/cron.{hourly,daily,weekly,monthly}` folders take their schedule from the `run-parts` lines in `/etc/crontab`; when anacron is installed they show as run by anacron.

**`tw proc [query]`** · v1.1 (`proc kill` · v1.3)
Top processes by CPU or memory.
- Columns: PID, user, CPU%, RSS, MEM%, started, command. `--sort cpu|mem`, `--top N` (default 15), `--all`.
- CPU% is measured over a short sample (about 0.5 s, with a spinner), not averaged since the process started.
- `query` filters by fuzzy match (case-insensitive subsequence) on name and command line, best matches first.
- `tw proc kill <pid|name>` goes through confirm. A name must equal the process name or executable basename exactly: fuzzy matching is for listing only. Each matching process is its own action. Same guards as `ports kill`: refuses PID 1, kernel threads and `tw` itself, and re-checks the start time and executable just before signalling so a reused PID is never hit. SIGTERM, `--force` SIGKILL, then waits and reports. Another user's process: `permission_denied` with a sudo hint.

**`tw updates`** · v1.1 (check)
Pending package updates, offline.
- Never runs `apt update`. Shows how old apt's package lists are and suggests `sudo apt update` when they are more than a day old. The age comes from the mtime of `/var/lib/apt/periodic/update-success-stamp` (written only after a successful update) when it exists, else of `/var/lib/apt/lists/partial` (touched by every `apt update`, even one that failed or changed nothing); the list files' own mtimes are the server's Last-Modified times and must not be used.
- Line format (checked on all three): `Inst <pkg> [<old>] (<new> <origin>:<release>/<suite>[, <origin>:<release>/<suite>…] [<arch>])`. Security means any suite ending in `-security` (Debian 12's is now `oldstable-security`). Works without root.
- Pending upgrades from apt's simulation (`apt-get -s dist-upgrade` "Inst" lines, which include the origin; the `apt` CLI's output is not stable), marking those from a `-security` origin. Phased updates (Ubuntu) are counted separately when apt reports them (none were phasing when the fact checks ran, even with `APT::Get::Never-Include-Phased-Updates=true` on Ubuntu 22.04 and 24.04, so that parser is tested with a constructed sample until a real one is captured).
- Reboot required (`/run/reboot-required` and the `.pkgs` list) and held packages (`apt-mark showhold`). Debian usually never writes that file, so a running kernel older than the newest installed one of the same flavour (everything after the ABI number: `generic`, `amd64`, `cloud-amd64`) is reported as a warning only.
- Exit 3 if security updates are pending (an origin whose suite ends in `-security`) or `/run/reboot-required` exists. Without apt: skipped with a warning.

**`tw boot`** · v1.1
Why startup is slow: `systemd-analyze time` totals (firmware, loader, kernel, userspace), the slowest units from `systemd-analyze blame` (`--top N`, default 10) and `systemd-analyze critical-chain` for the default target. Read-only. Without systemd as PID 1: a warning, exit 0.

**`tw dupes [dir]`** · v1.3
Duplicate files under a folder (default `$HOME`).
- Groups files by size, then by a hash of the first 64 KiB, then by a full SHA-256. Same scan rules as `tw disk` (one filesystem, never follows symlinks); skips `.git` and `node_modules`; `--min-size` (default `[dupes] min_size`, 1M); empty files ignored; hard links to the same inode are one file, not duplicates.
- Groups are sorted by wasted space (size × extra copies). The copy to keep follows a fixed rule shown in the output: oldest modification time, then shortest path, then alphabetical.
- Delete goes through confirm. Every other copy is an **opt-in** action (picker starts empty; `--yes` deletes nothing and says so). The kept copy is never in the plan. Before each delete the executor re-hashes the target and the kept copy and refuses if either changed or the kept copy is gone. The last copy of a group is never deleted.

**`tw snapshot`** · v1.3
Save the machine's state now, compare it later (e.g. before and after an upgrade or an install script).
- `tw snapshot [name]` writes `~/.local/state/toolwright/snapshots/<timestamp>[-name].json` (mode 0600, never overwrites): listening ports (proto, address, port, process name), installed packages (name, version), systemd services (enabled, running, failed), timers and cron jobs, docker containers (name, image, status), mounts, kernel, and users with a login shell. It reuses the other tools; no environment values, no file contents.
- Each snapshot records `as_root`: root sees other users' crontabs and every process name, so the data differs.
- `tw snapshot list`, `tw snapshot diff [A] [B]` (default: latest snapshot vs now) shows added, removed and changed items per section, with a warning when one side was taken as root and the other not. `--check` exits 3 if anything changed.
- `tw snapshot rm <name>` goes through confirm. Saving a snapshot is not destructive, so it needs no confirmation.

**`tw top`** · v1.4
Live TUI dashboard (bubbletea): CPU, memory, disk, network, top processes, containers, failed services, refreshed every second.

### 5.2 Network (`tw net`, `tw dns`, `tw ssl`, `tw http`, `tw share`)

**`tw net`** · v1.2
- Interfaces (name, state, MAC, IPv4/IPv6 addresses), default gateways (`/proc/net/route`, `/proc/net/ipv6_route`), DNS servers (`/etc/resolv.conf`; behind systemd-resolved's `127.0.0.53` stub, the real upstream servers from `resolvectl dns` when available).
- Public IPv4/IPv6 from `[net] public_ip_url` / `public_ip6_url`, and latency as a TCP connect time to `[net] latency_targets` (default `1.1.1.1:443`, `8.8.8.8:443`; no ICMP, so no root). Run in parallel with a 3 s timeout each.
- `--local` skips everything that leaves the machine.
- `tw net speed`: later (needs a third-party server).

**`tw dns <domain>`** · v1.2 (check)
- Queries A, AAAA, CNAME, MX, TXT and NS (`--type` to pick) against `[dns] resolvers` (default about 8 public ones: Cloudflare, Google, Quad9, OpenDNS, AdGuard, Control D…) plus the system resolver, in parallel with a 2 s timeout per query.
- Answers are sorted and compared per type: the table shows which resolvers agree, with TTLs and the rcode (NOERROR, NXDOMAIN, SERVFAIL, timeout).
- Exit 3 if resolvers that answered disagree on whether a record exists (e.g. NXDOMAIN or no answer vs records), or on NS, MX, TXT or CNAME. A/AAAA differences are normal for CDNs and geo-DNS, so they are a warning unless `--strict`. A failed resolver is a warning.
- Built on `golang.org/x/net/dns/dnsmessage`: always the FQDN with a trailing dot (no search domains), UDP with a TCP fallback when the answer is truncated, never `/etc/hosts`. The system resolver means the nameservers in `/etc/resolv.conf`, queried the same way. No network at all: `network_unavailable`.

**`tw ssl <domain...>`** · v1.0
For each domain: issuer, valid from/to, days left, SANs, chain validity, TLS version.
- Reads domains from args, `--file domains.txt`, or the config list.
- Exit code 3 if any certificate has fewer than `--warn-days` (default 14) days left.

**`tw http <url>`** · v1.2 (check)
- Status; redirects followed by hand (up to 10) and listed with status and location; timing for the final request via `httptrace` (DNS, connect, TLS, time to first byte, total); TLS version and certificate days left; key headers (server, content type, cache control, length).
- Security headers, each present or missing: HSTS, CSP, X-Frame-Options or CSP `frame-ancestors`, X-Content-Type-Options, Referrer-Policy, Permissions-Policy.
- The body is never printed (size only). `--method HEAD`. Never sends cookies or credentials; User-Agent `toolwright/<version>`. `--insecure` is never the default.
- Exit 3 if the final status is ≥ 400 or the request failed; missing headers are warnings.

**`tw share <file|dir>`** · v1.3
Temporary LAN share to a phone or another computer. Safe by default:
- Binds to the LAN address of the default-route interface (never `0.0.0.0`; `--bind` overrides) on a random port.
- The URL has a random 128-bit token path (`http://192.168.1.5:43121/<token>/`); anything without it is a 404. `--pin` adds a 6-digit PIN page on top.
- `--expire` (default `[share] expire`, 10m), `--once` stops after the first complete download, Ctrl-C stops.
- Prints the URL and a terminal QR code (on a TTY). Plain HTTP on the LAN, documented as such.
- Folders are streamed as a zip (no temp file); symlinks are never followed.
- `--json` prints one envelope (url, expires_at) when the server is ready, then keeps serving.
- `tw share --receive [dir]`: an upload form. Files land only in that folder (default `[share] receive_dir`), names are reduced to a safe base name, a clash gets a ` (1)` suffix via `CreateExclusive` (never overwrites), and size is capped per file (`--max-size`, default 2G).
- Never exposed through MCP.

### 5.3 Developer workflow (`tw repos`, `tw env`, `tw deps`, `tw db`, `tw mock`, `tw watch`)

**`tw repos [dir]`** · v1.0
Scans for git repos (default: configured project roots). Per repo: branch, dirty files count, ahead/behind, unpushed commits, stash count, last commit age.
- `--dirty` shows only repos needing attention
- **Offline by default:** ahead/behind is computed against the last fetched remote state; `--fetch` opts in to `git fetch` first.
- `tw repos pull`: fast-forward pull all clean repos (confirm)
- `tw repos prune [dir...]` · v1.3: deletes local branches already merged into the default branch (`origin/HEAD`, else `main` or `master`). Never the current branch, the default branch or `[repos] protected_branches` (default `main`, `master`, `develop`, `trunk`). Each branch is one action, deleted with `git branch -d` (never `-D`, so git itself refuses anything unmerged). Branches whose upstream is gone but that are not merged are shown blocked ("not merged: delete it yourself"). Uses local refs (offline); `--fetch` first if wanted. Remote branches are never touched.

**`tw env [dir]`** · v1.0
- Compares `.env` with `.env.example` (and `.env.*` variants): missing keys, extra keys, empty values
- **Secret leak check:** warns if `.env*` files are not git-ignored or are already tracked by git
- Scans staged files for common secret patterns (AWS keys, private keys, tokens)
- `tw env hook install`: adds a pre-commit hook that runs this check in hook mode (`tw env --hook`): only secrets or a tracked/staged env file block the commit; `.env`/`.env.example` drift is a warning. The hook file is created with `O_EXCL`.
- Exit code 3 on problems (CI-friendly)

**`tw deps [dir]`** · v1.4
Across all projects under a root: outdated and vulnerable dependencies for npm/pnpm/yarn and Go modules (uses each ecosystem's own audit tooling when installed), summarized in one table.

**`tw db backup|restore|list`** · v1.4
PostgreSQL (`pg_dump`/`pg_restore`) and MongoDB (`mongodump`/`mongorestore`), with named profiles from config, gzip, timestamped files, and retention (keep last N / N days). Restore always goes through confirm and shows the target DB clearly.

**`tw mock <file.json>`** · v1.4
Instant REST mock server from a JSON file (top-level keys become resources: GET list/one, POST, PUT, PATCH, DELETE, in-memory). `--port`, `--delay 200ms`, `--cors`.

**`tw watch "<cmd>"`** · v1.4
Re-run a command when files change. `--path`, `--ext go,ts`, `--debounce 300ms`, clear screen between runs.

### 5.4 Server & ops (`tw harden`, `tw service`, `tw logs`, `tw docker`, `tw ssh`)

**`tw harden`** · v1.4
Interactive checklist for a fresh Debian/Ubuntu server. Each step is detected first (skipped if already done), then shown in the confirm flow:
- create non-root sudo user, install SSH key, disable password + root SSH login
- ufw with sane defaults (allow SSH/80/443), fail2ban
- swap file if none, timezone, unattended-upgrades
- optional: docker install
- `tw harden --check`: audit only, prints a score and what is missing

**`tw service [name]`** · v1.1 (check)
- `tw service` lists system services (user services with `--user`) that have failed, are restarting, or restarted more than 3 times (`NRestarts`); `--all` lists every service with its state.
- `tw service <name>`: state, since when, main PID, memory, restart count and the last 10 log lines (journal access for system units needs root or the `adm`/`systemd-journal` group; otherwise that part is blocked with a hint).
- Exit 3 if a unit in the scope shown has failed: system units by default, user units only with `--user`. `tw service <name>` for a unit that does not exist: `not_found`. Under `sudo`, `--user` means `SUDO_USER`'s units (`--machine=<user>@.host`). `systemctl list-units` and `list-timers` use `--output=json` (works on systemd 249, 252 and 255: Ubuntu 22.04, Debian 12, Ubuntu 24.04). In `list-timers` JSON, `next`/`last` are µs since the epoch (0 = never) and `left` is not a duration, so it is ignored. `systemctl show` on a missing unit exits 0 with `LoadState=not-found`. Commands whose output tw parses run with `LC_ALL=C`.
- Read-only in v1.1.

**`tw service create|restart <name>`** · v1.4
Generates a systemd unit for an app (Node/Go/any command): working dir, env file, user, restart policy, then enables and starts it (confirm). `restart` goes through confirm.

**`tw logs <source...>`** · v1.2
- A source is a file path, or a systemd unit (`unit:nginx`, or a name that is not an existing path; `--user` for user units).
- Last `-n` lines (default 50) per source, merged by time where the timestamp can be parsed, each prefixed with its source name in its own color. `-f/--follow` follows (files survive rotation and truncation; units via `journalctl -f -o json`).
- `--grep <regex>`, `--since 1h` (native for journald; for files, common timestamp formats are parsed and unparsable lines kept), `--level error` (journald priority; for files a documented keyword heuristic: error, fatal, panic, crit).
- `--json` without follow: the envelope with `entries`. `--json --follow`: one JSON object per line (NDJSON), the one documented exception to the envelope.
- An unreadable file or journal is `permission_denied` with a hint (`adm` / `systemd-journal` group, or sudo).

**`tw docker`** · v1.1
- Containers (all): name, image, status, health, restart count, ports, and CPU% / memory for running ones (one non-streaming stats call per container, `stream=false`, in parallel, bounded, with a timeout). Not `one-shot=true`: it leaves `precpu_stats` empty, so CPU% cannot be computed; `stream=false` takes about 1 s because the daemon samples twice.
- Images (count, size, dangling), volumes (count, size, unused), networks, disk usage per category (`/system/df`), and container log file sizes (shown as "needs sudo" when unreadable).
- Highlights unhealthy, restarting and non-zero-exited containers. Read-only. No socket: skipped with a warning.

**`tw ssh`** · v1.2 (check)
- Keys in `~/.ssh`: type, bits, fingerprint, comment, permissions, and whether a private key has a passphrase (tested with `ssh-keygen -y -P "" -f <key>` exit status). Key material is never printed or stored.
- Unsafe permissions on `~/.ssh` or a private key (readable by group/others, wrong owner) are problems: exit 3. Keys without a passphrase are warnings.
- `authorized_keys` entries (type, fingerprint, comment, options such as `from=` and `command=`) and duplicates; hosts from `~/.ssh/config`.
- Failed SSH logins in the last 24 hours, counted by source address and user: the journal by syslog identifier (`journalctl -t sshd -t sshd-session`, not by unit: the unit is `ssh.service` on Debian 12 and Ubuntu 22.04 and socket-activated `ssh.socket` on 24.04; OpenSSH 9.8+ logs as `sshd-session`), else `/var/log/auth.log` (rsyslog is installed by default on Ubuntu, not on Debian 12). Lines counted: `Failed password|publickey for [invalid user] <user> from <addr>` and `Invalid user <user> from <addr>`. Needs root or `adm`/`systemd-journal`: without them journalctl still exits 0 (it only prints a hint), so tw checks first whether it runs as root or the process's own groups (`os.Getgroups`, not `/etc/group`, which changes only at the next login) include one of them, and shows the part as blocked with a hint.
- Under `sudo`, uses `SUDO_USER`'s `~/.ssh`.

### 5.5 Background monitor (`tw monitor`) · v1.4

A daemon (installable as a systemd user or system service via `tw monitor install`) that runs checks on an interval and sends alerts:
- site down / slow (HTTP checks from config)
- disk usage over threshold
- SSL expiring within N days
- container unhealthy / restarting
- high load sustained over N minutes

Notifiers: **Telegram bot**, **desktop** (`notify-send`), **webhook** (generic JSON POST). Alerts are de-duplicated (no spam) and a recovery notice is sent when the problem clears.
- `tw monitor test`: sends a test alert to every configured notifier
- `tw monitor status`: last results of every check

### 5.6 Personal productivity · v1.2

**`tw save <name> "<command>"` / `tw run <name> [key=value...]` / `tw saved`**
Bookmark long commands with placeholders, e.g. `tw save deploy "ssh {host} 'cd app && git pull'"`, then `tw run deploy host=prod`.
- Stored in `~/.config/toolwright/commands.toml` (0600, written atomically). Replacing an existing name goes through confirm and shows old and new. `--description`.
- Placeholders `{name}` and `{name:default}`. A missing value is a usage error listing what is needed.
- Values are **never parsed by the shell**. tw never builds a quoted string: each placeholder is replaced by a positional parameter (`"$1"`, `"$2"`…) and tw runs `sh -c <template> tw <value1> <value2>…`, so a value reaches the command as one literal argument. The saved template itself is the user's own command.
- `tw save` refuses a template with a placeholder inside single quotes (there `$1` would stay literal): usage error. Inside double quotes it is fine (`"$1"` expands to the value without re-parsing).
- The docs warn that a remote command given to `ssh` is parsed a second time by the remote shell, so values must not be placed in it unchecked.
- A test runs a template with the value `'; touch /tmp/pwned; '` (in a temp dir) and proves nothing extra ran.
- `tw run` prints the resolved command to stderr, then runs it with the terminal attached and exits with its exit status. `--dry-run` only prints it. `--json` captures stdout and stderr (1 MiB each, truncated beyond) into the envelope with `exit_code`.
- `tw saved` lists; `tw saved rm <name>` goes through confirm.
- Never exposed through MCP.

**`tw history [query]`**
- Reads bash (`$HISTFILE` or `~/.bash_history`, including `#timestamp` lines), zsh (extended `: ts:dur;cmd` format, multi-line entries) and fish (`~/.local/share/fish/fish_history`).
- Deduplicated (latest kept), newest first, fuzzy-filtered by `query`, `--limit`.
- On a terminal, a picker selects one entry and prints it to stdout (so `$(tw history docker)` works); `--copy` puts it on the clipboard via `wl-copy`, `xclip` or `xsel` if installed.
- Lines that match the `tw env` secret patterns are shown redacted, in `--json` too.
- Never exposed through MCP.

### 5.7 AI agent layer (the differentiator)

**`--json` everywhere** · v1.0 (required for every command from day one)

**`tw mcp`** · v1.1
Runs an MCP server over stdio so Claude Code and other agents can use Toolwright.
- **Read-only:** exposes `sys`, `ports` (list and lookup), `disk` (scan only), `repos` (status), `env` (check only), `ssl`, `dns`, `http`, `net`, `docker`, `logs` (at most 200 lines, no follow), `cron`, `proc` (list), `service`, `updates`, `boot`, `ssh` (never key material), `snapshot` (list and diff), `audit` (view).
- **Tools arrive with their commands:** v1.1 ships `sys`, `ports`, `disk`, `repos`, `env`, `ssl`, `proc`, `docker`, `service`, `updates`, `cron`, `boot` and `audit`; v1.2 adds `logs`, `dns`, `http`, `net` and `ssh`; v1.3 adds `snapshot`.
- **Never exposed:** anything that kills, deletes, writes or runs: `ports kill`, `proc kill`, `clean`, `disk` delete, `repos pull/prune`, `env hook install`, `config init/edit`, `dupes`, `snapshot` create/rm, `save`/`run`/`saved`, `share`. Also `history` (it can hold secrets).
- Each tool has its own explicit input schema with the command's read-only options. Flags that write, run something or never end are left out (e.g. `repos --fetch`, which runs `git fetch` and writes refs; `logs --follow`).
- Each result is the command's JSON envelope (`tool`, `version`, `ok`, `data`, `warnings`, `error`); `data` is the same struct the CLI prints (no second code path).
- Output limit per result (`[mcp] max_output`, default 32 KiB): when a result is larger, the largest list in `data` is cut until it fits, and the envelope gets `"truncated": true` and a `hint` to narrow the query. These two fields exist only in MCP results.
- `logs` through MCP accepts systemd units, and files whose `filepath.EvalSymlinks` result is under `/var/log` or a folder in `[mcp] logs_allow`; anything else is refused. Line count capped at 200.
- Every result is redacted centrally in the MCP layer, for every tool: each string in `data` (via its generic JSON form, before the output limit is applied), each warning and the error message. Redaction uses the `tw env` secret patterns, plus patterns used only here and in the audit log (`password=`, `--password`, `Authorization:`, `Bearer`; the value is masked, the name kept), and strips URL userinfo, query string and fragment. Redaction is best-effort, and the docs say so.
- `repos` and `env` run git, which reads the repo's own config. Over MCP, `repos.dirs` and `env.dir` must resolve (`filepath.EvalSymlinks`) to a path inside `[general] project_roots`, or the call is a `usage` error naming that setting. Every git call tw makes (CLI too) passes `-c core.fsmonitor=false`, so a repo cannot make tw run a program; `git status` still applies the repo's filters (`filter.*.clean`), exactly as when the user runs git.
- Each call has a deadline (120 s); a tool that runs past it returns an `internal` error asking to narrow the query. A crashed tool returns `tool X crashed: <value>`; the stack trace goes only to the debug log.
- Every tool call is appended to the audit log (caller `mcp`, tool, redacted arguments, ok or error code).
- `--offline` hides the tools that use the network (`ssl`, `dns`, `http`, `net` public parts).
- The MCP code is only initialized by `tw mcp`, so other commands' cold start is unchanged.
- `tw mcp install claude` prints `claude mcp add toolwright -- tw mcp` and a JSON snippet for other clients. It never edits config files.
- `--allow-write` with the plan-token flow is v1.4.

**`tw audit`** · v1.1 (viewer)
Append-only log (`~/.local/state/toolwright/audit.jsonl`, writer since v1.0) of every destructive action and every MCP tool call: time, caller (cli/mcp), tool, args, result. `tw audit [--since 1d] [--tool clean] [--caller mcp] [--limit 50]`. Damaged or partial lines are skipped and counted in a warning.
- v1.1 adds the entry fields `args` and `error_code` (additive). Values in `args`, and the `target` and `error` strings, are redacted with the `tw env` secret patterns; URLs lose their userinfo, query string and fragment.
- At 10 MiB the log is rotated to `audit.jsonl.1` by rename only (replacing an older `.1`), keeping mode 0600; entries are never rewritten. The viewer reads both files.

### 5.8 Meta commands · v1.0
- `tw version`
- `tw doctor`: checks the environment (git, docker socket access, sudo, optional tools) and suggests fixes
- `tw completion bash|zsh|fish`
- `tw config init|edit|path|show`
- `tw version --check` · v1.2: asks the GitHub releases API for the latest version (only when the user runs it, never in the background), compares it with this one, and prints how to upgrade for the way tw was installed (`.deb` owned by dpkg: apt or install.sh; otherwise `go install`). No network: a clear error, exit 1.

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
trash_older_than = "30d"          # v1.3

[ssl]
domains = ["example.com", "api.example.com"]
warn_days = 14

# --- v1.1 to v1.3: each section arrives with its command ([mcp] v1.1; [net], [dns] v1.2; [repos], [share], [dupes] v1.3) ---
[repos]
protected_branches = ["main", "master", "develop", "trunk"]   # never deleted by tw repos prune

[net]
public_ip_url = "https://api.ipify.org"
public_ip6_url = "https://api6.ipify.org"
latency_targets = ["1.1.1.1:443", "8.8.8.8:443"]

[dns]
resolvers = []                    # empty = the built-in list of public resolvers

[share]
expire = "10m"
receive_dir = "~/Downloads/tw-share"
max_size = "2G"

[dupes]
min_size = "1M"

[mcp]
max_output = "32K"
logs_allow = []                   # extra folders whose files the MCP logs tool may read (besides /var/log)
# --- v1.4 ---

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
2. **APT repository** (v1.3) hosted on GitHub Pages (signed with a GPG key):
   ```bash
   curl -fsSL https://shariffcc.github.io/toolwright/key.gpg | sudo gpg --dearmor -o /usr/share/keyrings/toolwright.gpg
   echo "deb [signed-by=/usr/share/keyrings/toolwright.gpg] https://shariffcc.github.io/toolwright stable main" | sudo tee /etc/apt/sources.list.d/toolwright.list
   sudo apt update && sudo apt install toolwright
   ```
   - `scripts/build-apt-repo.sh` rebuilds the whole repo (`dists/stable/main`, `pool/`) from the `.deb` assets of **every published release** (downloaded with `gh`), signs it (`InRelease`, `Release.gpg`) and puts it next to the website in `_site/`.
   - Every Pages deploy runs it, the release-triggered one and a manual `workflow_dispatch` alike. Each deploy replaces the whole site, so a deploy that skipped it would wipe the repo.
   - Releases are created as drafts (`.goreleaser.yaml` `draft: true`), so their assets exist before the `published` event. The script still fails clearly if a release lacks `checksums.txt` or its amd64 or arm64 `.deb`, and verifies each `.deb` against `checksums.txt`.
   - The private key lives only in Actions secrets (`APT_GPG_PRIVATE_KEY`, `APT_GPG_PASSPHRASE`); the public key is served as `key.gpg`. Nothing private is committed.
   - Tooling: `apt-ftparchive` (from `apt-utils`; stateless, which fits rebuilding the whole repo on every deploy).
   - CI test: build the repo from the snapshot `.deb`s, then `apt install toolwright` from it in fresh `debian:12` and `ubuntu:24.04` containers.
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
- [x] CI green; tagged release `v1.0.0` published with `.deb` assets

### v1.1
Commands: `mcp` (read-only), `proc` (list), `docker`, `service`, `updates`, `cron`, `boot`, `audit` (viewer).

Done when:
- [x] Every v1.1 command above is built, with `--json` (shared envelope, golden tests), `docs/<command>.md`, a README example, and a check in the Debian 12 / Ubuntu 24.04 integration tests (which also prove systemd- and docker-based commands skip cleanly where those are missing)
- [x] `tw mcp` exposes exactly the v1.1 read-only tools of §5.7, enforces the output limit and audits every call, proven by a test that drives it as an MCP client
- [x] No breaking change to v1.0 JSON fields, error codes, exit codes, commands or flags
- [x] tw's cold start (`tw version`, package init) still under 50 ms; binary size noted in the release notes
- [ ] CI green; tagged release `v1.1.0` published with `.deb` assets

### v1.2
Commands: `logs`, `net`, `dns`, `http`, `ssh`, `save`/`run`/`saved`, `history`, `version --check`, and their MCP tools (`logs`, `net`, `dns`, `http`, `ssh`).

Done when:
- [ ] Every v1.2 command above is built, with `--json`, golden tests, `docs/<command>.md`, a README example and an integration check
- [ ] `save` replace and `saved rm` go through confirm, with a test proving `--dry-run` changes nothing
- [ ] No breaking change to v1.0/v1.1 JSON fields, error codes, exit codes, commands or flags
- [ ] CI green; tagged release `v1.2.0` published with `.deb` assets

### v1.3
Commands: `proc kill`, `repos prune`, `dupes`, `snapshot` (+ list/diff/rm, MCP list/diff), `share` (+ `--receive`), new `clean` categories (trash, thumbnails; flatpak report), APT repository.

Done when:
- [ ] Every v1.3 command above is built, with `--json`, golden tests, `docs/<command>.md`, a README example and an integration check
- [ ] Every new destructive path (`proc kill`, `repos prune`, `dupes`, new `clean` categories, `snapshot rm`) goes through confirm, with a test proving `--dry-run` changes nothing
- [ ] No breaking change to earlier JSON fields, error codes, exit codes, commands or flags
- [ ] APT repo live and tested by installing from it in fresh containers
- [ ] CI green; tagged release `v1.3.0` published with `.deb` assets

### v1.4
`monitor` (+Telegram/desktop/webhook), `harden`, `service create|restart`, `db`, `deps`, `mock`, `watch`, `top` (TUI dashboard), `mcp --allow-write` with the plan-token flow.

### Later (ideas)
`tw net speed` (needs a third-party server), `tw tunnel` (expose a local port through the user's own server), `tw backup` (restic-style folder backups), plugin system (`tw-<name>` executables on PATH, git-style).
