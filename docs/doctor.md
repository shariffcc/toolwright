# tw doctor

Checks that what Toolwright relies on is available and suggests fixes. It
only inspects; it never changes anything.

```
tw doctor [--json]
```

## Checks

| Check | ok / info / warn / fail |
|---|---|
| operating system | Debian 12+ and Ubuntu 22.04+ are supported; derivatives are `info` |
| config file | missing is `info` (defaults are used); a broken file is `fail` |
| audit log directory | `~/.local/state/toolwright` must be writable |
| privileges | whether the user can use sudo (needed only for system items in `tw clean`) |
| docker | daemon reachable, version; no access is `warn` with the fix |
| git, apt-get, journalctl, snap | found on `PATH`; missing optional tools are `info` |

## Example

```console
$ tw doctor
CHECK                STATUS  DETAIL
operating system     ok      Ubuntu 24.04.5 LTS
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

## JSON

`data.checks[]` has name, status, detail and fix. `data.counts` maps each
status to how many checks had it.

## Exit codes

0 unless a check has status `fail`, then 3.
