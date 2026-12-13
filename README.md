<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/logo-dark.svg">
    <img src="assets/brand/logo-light.svg" alt="Toolwright" width="476">
  </picture>
</p>

<p align="center"><b>Crafted tools for your terminal.</b></p>

<p align="center">
  <a href="https://github.com/shariffcc/toolwright/actions/workflows/ci.yml"><img src="https://github.com/shariffcc/toolwright/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="MIT License"></a>
</p>

Toolwright (`tw`) is one fast, offline-first CLI that bundles everyday system,
network, dev and ops tools for Debian and Ubuntu. It is built for humans and,
safely, for AI agents: every command can print a stable JSON envelope, and
anything that deletes or kills shows a plan first and supports `--dry-run`.

> **Status:** v0.1 is feature-complete and being tested; the first release is
> coming soon. See [PLAN.md](PLAN.md) for the spec and roadmap.

## Commands (v0.1)

| Command | What it does | Docs |
|---|---|---|
| `tw sys` | Host, CPU, memory, swap, disks, temperature and battery at a glance, with warnings | [sys](docs/sys.md) |
| `tw ports [port]` | Listening sockets with their process, user and docker container | [ports](docs/ports.md) |
| `tw ports kill <port>` | Safely stop what holds a port (never PID 1, kernel threads or containers) | [ports](docs/ports.md) |
| `tw disk [path]` | What is using space, known space hogs, interactive delete | [disk](docs/disk.md) |
| `tw clean` | Reclaim space from apt, journal, old kernels, snaps, Docker, `node_modules`, caches | [clean](docs/clean.md) |
| `tw repos [dir]` | Status of every git repo under your project roots; `tw repos pull` fast-forwards clean ones | [repos](docs/repos.md) |
| `tw env [dir]` | `.env` vs `.env.example`, git-ignore/tracked checks, staged secret scan; pre-commit hook | [env](docs/env.md) |
| `tw ssl <domain...>` | Certificate expiry, issuer, chain, SANs and TLS version (exit 3 when expiring) | [ssl](docs/ssl.md) |
| `tw doctor` | Checks the environment (OS, config, sudo, Docker, tools) and suggests fixes | [doctor](docs/doctor.md) |
| `tw config init\|path\|show\|edit` | Manage the TOML config file | [config](docs/config.md) |
| `tw completion bash\|zsh\|fish` | Shell completion scripts | [completion](docs/completion.md) |
| `tw version` | Version and build information | [version](docs/version.md) |

## Examples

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
$ tw ports
PROTO  ADDRESS    PORT  PID  PROCESS   USER      CONTAINER
udp    0.0.0.0    53    300  dnsmasq   root      -
tcp    127.0.0.1  5432  200  postgres  postgres  -
tcp    0.0.0.0    8080  -    ?         root      web
```

```console
$ tw clean --dry-run
· needs root: journal (run `sudo tw clean --only journal`)
Plan: clean up journal, docker, caches
#  ACTION                                                 TARGET                       SIZE       STATUS
1  Delete journal logs older than 7d                      journalctl --vacuum-time=7d  8.0 MiB    needs sudo
2  Remove 25 dangling (untagged, unused) docker image(s)  docker image prune           1.6 GiB    ready
3  Remove unused docker build cache                       docker builder prune         3.3 GiB    ready
4  Delete the Go build cache (~/.cache/go-build)          /home/you/.cache/go-build    651.8 MiB  ready
Estimated space freed: 5.5 GiB
· dry run: nothing was changed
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

`tw disk` and `tw doctor` examples are in their docs pages.

## Install

Debian packages (`.deb` for amd64 and arm64) will be attached to the first
GitHub release. Until then, install with Go or build from source.

**With Go** (1.27+):

```bash
go install github.com/shariffcc/toolwright/cmd/tw@latest
```

**From source:**

```bash
git clone https://github.com/shariffcc/toolwright.git
cd toolwright
make build          # -> bin/tw
sudo install bin/tw /usr/local/bin/tw
```

Shell completion:

```bash
tw completion bash | sudo tee /etc/bash_completion.d/tw >/dev/null
tw completion zsh  > "${fpath[1]}/_tw"
tw completion fish > ~/.config/fish/completions/tw.fish
```

The `.deb` installs `tw` and a `toolwright` alias, so if another tool already
owns `tw` on your system you can use `toolwright` instead.

## Global flags

| Flag | Meaning |
|---|---|
| `--json` | Machine-readable JSON on stdout (no colors, no spinners) |
| `--plain` | No colors or box drawing (for piping) |
| `--dry-run` | Show what would happen, change nothing |
| `-y, --yes` | Skip confirmations (the plan is still printed) |
| `-q, --quiet` | Errors only |
| `-v, --verbose` | Debug logs on stderr |
| `--config <path>` | Use another config file |

Data goes to stdout and human messages go to stderr. `NO_COLOR` is respected,
and output switches to plain automatically when stdout is not a terminal.

## Scripting and AI agents

With `--json`, every command prints the same envelope:

```json
{
  "tool": "version",
  "version": "0.1.0",
  "ok": true,
  "data": { "version": "0.1.0", "go_version": "go1.27.5", "platform": "linux/amd64" },
  "warnings": [],
  "error": null
}
```

On failure `ok` is `false` and `error` is `{"code": "...", "message": "..."}`,
where `code` is a stable identifier that maps to the exit code:

| Exit | Code | Meaning |
|---|---|---|
| 0 | | Success |
| 1 | `internal` | General error |
| 2 | `usage` | Bad usage or invalid arguments |
| 3 | `check_failed` | A check failed (for example `tw ssl`, `tw env`); useful in CI |
| 4 | `permission_denied` | Permission denied (try `sudo`) |
| 5 | `aborted`, `confirmation_required` | Aborted at the prompt, or confirmation needed but not possible |

### Safety

Commands that delete, kill or overwrite something always:

1. build a plan and print it,
2. stop there with `--dry-run`,
3. ask for confirmation unless `--yes` is given,
4. refuse with exit 5 instead of hanging when there is no terminal to ask on,
5. report the result of each action and append it to an audit log in
   `~/.local/state/toolwright/`.

When run with `sudo`, user paths (home, caches, config) resolve to the user who
ran `sudo`, not `/root`.

## Configuration

`tw config init` writes a commented config file to
`~/.config/toolwright/config.toml`. Everything works without one.

```bash
tw config init    # create the file
tw config show    # print the effective config
tw config edit    # open it in $EDITOR
```

## Development

```bash
make build              # build bin/tw
make test               # unit tests
make check              # build, vet, lint (Docker) and tests
make brand              # regenerate logo and icons in assets/brand/
make test-integration   # run every command (incl. kill/delete) in Debian 12 and Ubuntu 24.04 containers
make release-snapshot   # .deb and archives in dist/ (Docker)
make test-deb           # install the .deb in Debian 12 and Ubuntu 24.04 containers
```

The layout and conventions are described in [PLAN.md](PLAN.md).

## License

[MIT](LICENSE)
