# tw version

Print the version, commit, build date, Go version and platform.

```
tw version [--check] [--json]
tw --version
```

On a terminal, `tw version` also shows the logo banner. With `--json`:

```json
{
  "tool": "version",
  "version": "1.0.0",
  "ok": true,
  "data": {
    "version": "1.0.0",
    "commit": "abc1234",
    "date": "2026-12-11T00:00:00Z",
    "go_version": "go1.27.5",
    "platform": "linux/amd64"
  },
  "warnings": [],
  "error": null
}
```

## --check (v1.2)

`tw version --check` asks the GitHub releases API for the latest release
(`api.github.com/repos/shariffcc/toolwright/releases/latest`), only when
you run it: tw never checks in the background. It compares that version
with this binary's (semantic versions; a pre-release is older than its
release) and says how to upgrade for the way tw was installed:

| Installed as | Detected by | Upgrade |
|---|---|---|
| `apt` | dpkg owns the binary and `/etc/apt/sources.list.d/toolwright.list` (or `.sources`) exists | `sudo apt update && sudo apt install --only-upgrade toolwright` |
| `deb` | dpkg owns the binary (`dpkg -S`, or `/var/lib/dpkg/info/toolwright.list` when dpkg cannot run) | re-run the install script: `curl -fsSL https://raw.githubusercontent.com/shariffcc/toolwright/main/scripts/install.sh \| sh` |
| `script` | a `toolwright` binary no package owns (the install script's toolwright-only mode) | the install script, as above |
| `go` | anything else | `go install github.com/shariffcc/toolwright/cmd/tw@latest` |

```console
$ tw version --check
tw 1.2.0
  commit:   abc1234
  built:    2026-12-11T00:00:00Z
  go:       go1.27.5
  platform: linux/amd64

  latest:    1.3.0 (2026-12-01)
  status:    update available: 1.2.0 -> 1.3.0
  installed: apt (/usr/bin/tw)
  upgrade:   sudo apt update && sudo apt install --only-upgrade toolwright
  release:   https://github.com/shariffcc/toolwright/releases/tag/v1.3.0
```

The status is `up_to_date`, `update_available`, `newer` (this build is
ahead of the latest release) or `dev` (a development build with no
version to compare; the upgrade command is shown anyway).

With `--json`, `data` holds the usual fields plus `check`: current,
latest (version, url, published_at), status, and install (method,
executable, upgrade).

Exit codes: 0 whether or not an update exists. 1 with
`network_unavailable` only when the network is truly unreachable (no
route, a DNS timeout, or a DNS failure with no default route). Any other
failure is exit 1 with `internal` and the cause in the message: a TLS
error, a refused connection, or GitHub answering with an error (e.g. 403
when its rate limit is hit).
