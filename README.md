<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/logo-dark.svg">
    <img src="assets/brand/logo-light.svg" alt="ToolWright" width="480">
  </picture>
</p>

<p align="center"><b>All-in-one toolkit for Debian Linux.</b></p>

<p align="center">
  <a href="https://github.com/shariffcc/toolwright/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/shariffcc/toolwright/ci.yml?branch=main&style=flat-square&label=CI"></a>
  <img alt="Debian 12" src="https://img.shields.io/badge/Debian-12-E95420?style=flat-square">
  <img alt="Ubuntu 24.04" src="https://img.shields.io/badge/Ubuntu-24.04-F4834F?style=flat-square">
  <img alt="Go 1.27" src="https://img.shields.io/badge/Go-1.27-77216F?style=flat-square">
  <a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-AEA79F?style=flat-square"></a>
</p>

<p align="center">
  <a href="https://shariffcc.github.io/toolwright/">Website</a> ·
  <a href="#install">Install</a> ·
  <a href="#commands">Commands</a> ·
  <a href="#examples">Examples</a> ·
  <a href="#safety">Safety</a> ·
  <a href="#scripts-and-ai-agents">Scripts &amp; AI agents</a> ·
  <a href="CONTRIBUTING.md">Contributing</a>
</p>

**ToolWright** (`tw`) is one small program for the everyday jobs on a Debian or Ubuntu machine: see what's using a port, why the disk is full, which repos have unpushed work, or when a certificate expires. It works offline, with no setup.

Anything that deletes or stops something shows you a plan first and asks before it acts. `--dry-run` shows the plan and changes nothing.

## Install

On Debian 12+ or Ubuntu 22.04+ (amd64 or arm64), the install script downloads the `.deb` for your machine from the latest release, checks it against the release's `checksums.txt`, and installs it with apt:

```sh
curl -fsSL https://raw.githubusercontent.com/shariffcc/toolwright/main/scripts/install.sh | sh
```

If `/usr/bin/tw` already belongs to another program, the script leaves it alone, installs only `/usr/local/bin/toolwright`, and tells you so.

Or install the `.deb` yourself from the [releases page](https://github.com/shariffcc/toolwright/releases):

```sh
curl -fsSLO https://github.com/shariffcc/toolwright/releases/download/v1.0.0/toolwright_1.0.0_$(dpkg --print-architecture).deb
sudo apt install ./toolwright_1.0.0_*.deb
```

The package installs `/usr/bin/tw`, a `/usr/bin/toolwright` symlink, man pages and shell completions. Remove it with `sudo apt remove toolwright`.

With Go installed, you can also use:

```sh
go install github.com/shariffcc/toolwright/cmd/tw@latest
```

or build from source:

```sh
git clone https://github.com/shariffcc/toolwright.git && cd toolwright
make build && sudo install bin/tw /usr/local/bin/tw
```

Then run `tw` to see every command. Shell completion for bash, zsh and fish: see [docs/completion.md](docs/completion.md).

## Commands

| Command | What it does |
|---|---|
| [`tw sys`](docs/sys.md) | Host, CPU, memory, disks, temperature and battery at a glance |
| [`tw ports`](docs/ports.md) | What is listening on which port, with its process, user and Docker container |
| [`tw ports kill <port>`](docs/ports.md) | Safely stop whatever holds a port |
| [`tw disk [path]`](docs/disk.md) | What is using space, with known space hogs; pick what to delete |
| [`tw clean`](docs/clean.md) | Free space: apt cache, old logs, old kernels, snaps, Docker, `node_modules`, caches |
| [`tw repos [dir]`](docs/repos.md) | Status of all your git repos; `tw repos pull` updates the clean ones |
| [`tw env [dir]`](docs/env.md) | Check `.env` against `.env.example`, and catch secrets before you commit |
| [`tw ssl <domain>`](docs/ssl.md) | Certificate expiry, issuer, chain and TLS version |
| [`tw mcp`](docs/mcp.md) | Let AI agents (Claude Code and other MCP clients) inspect this machine with read-only tools |
| [`tw doctor`](docs/doctor.md) | Check your setup and suggest fixes |
| [`tw config`](docs/config.md) | Create, show or edit the config file (optional) |
| [`tw version`](docs/version.md) | Version and build information |

## Examples

```console
$ tw ports
PROTO  ADDRESS    PORT  PID  PROCESS   USER      CONTAINER
udp    0.0.0.0    53    300  dnsmasq   root      -
tcp    127.0.0.1  5432  200  postgres  postgres  -
tcp    0.0.0.0    8080  -    ?         root      web
```

```console
$ tw clean --dry-run
Plan: clean up journal, docker, caches
#  ACTION                                           TARGET                       SIZE       STATUS
1  Delete journal logs older than 7d                journalctl --vacuum-time=7d  8.0 MiB    needs sudo
2  Remove stopped docker container old-db (exited)  4f9a0c1b2d3e                 12.0 KiB   ready
3  Remove dangling (untagged, unused) docker image  a1b2c3d4e5f6                 1.1 GiB    ready
4  Delete the Go build cache (~/.cache/go-build)    /home/you/.cache/go-build    651.8 MiB  ready
Estimated space freed: 1.7 GiB
· dry run: nothing was changed
```

<details>
<summary>More examples: sys, disk, repos, env, ssl, doctor, config, completion, version</summary>

```console
$ tw sys
box · Debian GNU/Linux 12 (bookworm)
  kernel:  6.1.0-18-amd64 (amd64)
  uptime:  3d
  cpu:     AMD Ryzen 7 5800U · 16 cores · 12% · load 0.52 0.41 0.30
  memory:  6.0 GiB / 16.0 GiB (38%)
  swap:    disabled
  temp:    48°C (k10temp_tctl)
  battery: 81% Discharging

MOUNT  FS    SIZE       USED       FREE      USE%
/      ext4  500.0 GiB  460.0 GiB  40.0 GiB  92%
```

```console
$ tw disk
/home/you · 120.0 GiB in 812345 files
DIRECTORY   SIZE      FILES
~/projects  60.0 GiB  500000
~/.cache    12.0 GiB  90000

Space hogs (top 2 of 5) · 6.0 GiB
KIND          PATH                         SIZE       UNCHANGED
node_modules  ~/projects/web/node_modules  900.0 MiB  6w
target        ~/projects/cli/target        3.0 GiB    3d

System (clean with tw clean)
CATEGORY  SIZE     CLEAN WITH
journal   8.0 MiB  tw clean --only journal
snaps     -        snap not found
docker    1.6 GiB  tw clean --only docker
```

```console
$ tw repos
REPO  BRANCH      DIRTY      AHEAD  BEHIND  UNPUSHED  STASH  LAST COMMIT  STATUS
api   main        -          -      -       -         -      2d ago       ok
web   feat/login  3 (1 new)  2      -       2         1      5w ago       dirty, unpushed, stash
old   (detached)  -          -      4       -         -      1y ago       detached, behind
3 repo(s), 2 need attention
```

```console
$ tw env
/home/you/api · template: .env.example
  files: .env (3 keys)

✗ .env  PORT is in .env.example but missing from .env
    → add PORT=... to .env
✗ .env:2  API_KEY is empty
    → set a value for API_KEY in .env
· .env:3  DEBUG is not in .env.example

✗ 2 problem(s)
```

```console
$ tw ssl example.com old.example.com
DOMAIN           STATUS    DAYS  EXPIRES     ISSUER      TLS
example.com      ok        73    2027-02-22  Example CA  TLS 1.3
old.example.com  expiring  5     2027-02-22  Example CA  TLS 1.2
tw: 1 of 2 certificate(s) need attention
```

```console
$ tw doctor
CHECK                STATUS  DETAIL
operating system     ok      Ubuntu 24.04.3 LTS
config file          info    not created, using defaults
audit log directory  ok      /home/you/.local/state/toolwright
privileges           ok      user can use sudo (needed only for system items in tw clean)
docker               ok      Docker 29.1.3 (API 1.52) at /var/run/docker.sock
git                  ok      /usr/bin/git
apt-get              ok      /usr/bin/apt-get
journalctl           ok      /usr/bin/journalctl
snap                 info    not found (used by tw disk / tw clean (old snap revisions))

Suggested fixes
  config file: tw config init
```

```console
$ tw config path
/home/you/.config/toolwright/config.toml
· file does not exist yet; create it with 'tw config init'
$ tw config init --dry-run
· dry run: would create /home/you/.config/toolwright/config.toml
```

```console
$ tw completion bash | sudo tee /etc/bash_completion.d/tw >/dev/null
$ tw completion zsh > "${fpath[1]}/_tw"
$ tw completion fish > ~/.config/fish/completions/tw.fish
```

The `.deb` already installs completions for `tw` and `toolwright`; these are for `go install` or source builds.

```console
$ tw version
tw 1.0.0
  commit:   1a2b3c4
  built:    2026-12-14T10:00:00Z
  go:       go1.27.5
  platform: linux/amd64
```
</details>

## Safety

Every command that deletes, stops or overwrites something:

1. prints a plan of exactly what it will do,
2. stops there with `--dry-run`,
3. asks before acting (`--yes` skips the question; the plan is still printed),
4. refuses instead of hanging when there is no terminal to ask on,
5. logs each action to `~/.local/state/toolwright/`.

`tw ports kill` never touches PID 1, kernel threads or containers. `tw disk` and `tw clean` refuse system folders and mount points. With `sudo`, paths like your home and caches still point to your user, not `/root`.

## Scripts and AI agents

| Flag | Meaning |
|---|---|
| `--json` | JSON on stdout, no colors |
| `--plain` | No colors or box drawing |
| `--dry-run` | Show what would happen, change nothing |
| `-y, --yes` | Don't ask for confirmation |
| `-q, --quiet` | Errors only |

With `--json`, every command prints the same shape, so scripts and AI agents can rely on it:

```json
{
  "tool": "version",
  "version": "1.0.0",
  "ok": true,
  "data": { "version": "1.0.0", "go_version": "go1.27.5", "platform": "linux/amd64" },
  "warnings": [],
  "error": null
}
```

On failure, `ok` is `false` and `error` holds a stable `code` and a `message`.

`tw mcp` serves the read-only commands to AI agents over MCP, with the same
envelope as results. Nothing it exposes kills, deletes, writes or runs
anything, and every call is written to the audit log:

```console
$ tw mcp install claude
Add Toolwright to Claude Code:

  claude mcp add toolwright -- tw mcp
...
$ claude mcp add toolwright -- tw mcp
```

<details>
<summary>Exit codes</summary>

| Exit | Code | Meaning |
|---|---|---|
| 0 | | Success |
| 1 | `internal`, `not_found` | General error, or the thing to act on doesn't exist (e.g. `tw ports kill` on a port nobody uses) |
| 2 | `usage` | Bad usage or arguments |
| 3 | `check_failed` | A check failed (`tw ssl`, `tw env`): handy in CI |
| 4 | `permission_denied` | Needs more permissions (try `sudo`) |
| 5 | `aborted`, `confirmation_required` | Cancelled, or needed a confirmation it couldn't ask for |
</details>

## Good to know

- **Made for Debian 12 and Ubuntu 24.04**, and tested on both. Most commands work on any Linux; the apt parts of `tw clean` need a Debian-based system. macOS and Windows aren't supported.
- **Works from any shell** (bash, zsh, fish, sh): `tw` is a single program, not a shell plugin.
- **No config needed.** `tw config init` writes a commented file to `~/.config/toolwright/config.toml` if you want to change defaults.
- **Plays well with pipes.** Output turns plain when it isn't going to a terminal, and `NO_COLOR` is respected.
- **Also called `toolwright`.** Every install method gives you the `toolwright` name too; if another program already uses `tw`, the install script installs only `toolwright`.

## Contributing

Bug reports, ideas and pull requests are welcome. To contribute code, fork the repo, make your change on a branch, and open a pull request. [CONTRIBUTING.md](CONTRIBUTING.md) walks through it step by step. The full design is in [PLAN.md](PLAN.md).

## Credits and license

Made by [Sharif](https://shariff.cc). Built with [Cobra](https://github.com/spf13/cobra), [Lip Gloss and Huh](https://github.com/charmbracelet), [gopsutil](https://github.com/shirou/gopsutil) and [go-toml](https://github.com/pelletier/go-toml).

ToolWright is free software under the [MIT license](LICENSE).
