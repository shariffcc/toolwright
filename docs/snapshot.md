# tw snapshot

Save the machine's state now, compare it later: before and after an
upgrade, an install script or a config change.

```
tw snapshot [name]                     save a snapshot
tw snapshot list                       list saved snapshots
tw snapshot diff [A] [B] [--check]     what changed (default: the latest vs now)
tw snapshot rm <name>                  delete one (asks first)
```

| Flag | Meaning |
|---|---|
| `--check` | `diff` only: exit 3 when anything changed |

## What is saved

A snapshot is a JSON file in `~/.local/state/toolwright/snapshots/`
(`$XDG_STATE_HOME` if set), named `<UTC time>[-name].json`, e.g.
`20261214T090000Z-before-upgrade.json`. It is created with mode 0600 and
never replaces an existing file; two snapshots in the same second get the
next free second in their file name (`taken_at` inside stays exact). Under
sudo the file goes to the invoking user's folder and is handed to that
user, with every folder tw created on the way (on a fresh account
`~/.local` and `~/.local/state` too), so a later `tw snapshot diff`
without sudo can read it.

Each snapshot holds:

| Section | Items (key: what counts as a change) |
|---|---|
| `kernel` | the running kernel release |
| `ports` | listening sockets, `proto address:port`: the process name (`?` when tw could not see it) |
| `packages` | installed Debian packages (`dpkg-query`), name: version |
| `services` | systemd system services, name: enabled state (`enabled`, `disabled`, `static`, `masked`...) and `active`, `inactive` or `failed` |
| `jobs` | crontab lines, cron folder scripts and systemd timers (as `tw cron` finds them), kind and source: schedule as written, command, user |
| `containers` | docker containers, name: image and state (`running`, `exited`...) |
| `mounts` | mounted filesystems, mount point: device and type |
| `users` | accounts with a login shell in `/etc/passwd`, name: uid, home, shell |

Plus the hostname, `taken_at`, the name, `format` (1) and `as_root`.

It reuses the other commands' code (`tw ports`, `tw cron`, `tw docker`, the
systemd client) and stores **no environment values and no file contents**:
no command lines of processes, no passwd comment field, no container
environment.

**Credentials in cron jobs are masked.** As root, a snapshot holds every
user's crontab lines, which often carry secrets. Before saving, tw
replaces with `[redacted]`: the values of `NAME=value` assignments at the
start of a command (`PGPASSWORD=… pg_dump`, also after `;`, `&&`, `|`,
`env` and `export`), mysql's `-pPASSWORD`, the password of `-u
user:password`, values after secret-looking names (`token=`, `api_key:`,
`--client-secret=`, `X-Api-Key:`, `--password`, `Authorization:`,
`Bearer`), well-known token formats, and URL credentials and query
strings. This is best-effort: a secret passed any other way (e.g. as a
plain argument) is stored as written. A changed secret is not shown as
a change.

**Nothing volatile is stored**, so a diff a minute later shows nothing:
no PIDs, uptimes, next run times, memory, CPU, container status text ("Up
3 hours") or mount options. Some things still come and go by themselves
and are left out on purpose:

- UDP sockets on a port in the kernel's ephemeral range
  (`/proc/sys/net/ipv4/ip_local_port_range`): those are clients (DNS
  lookups, browsers), not services;
- services: every installed unit file is listed (with `inactive` when
  systemd has not loaded it); a unit without a unit file of its own (a
  template instance such as `getty@tty1.service`, or a transient unit) is
  listed only while it is active or failed;
- mounts of kernel pseudo filesystems (`proc`, `sysfs`, `cgroup2`...) and
  anything under `/proc`, `/sys`, `/dev`, `/run/user`, `/run/docker`,
  `/run/netns`, `/var/lib/docker`, `/var/lib/containerd`, `/snap`,
  `/var/snap` and `/run/snapd`.

A service starting or a timer's job running at the moment of the diff can
still show up as a change.

**Root sees more.** As root tw sees every user's crontab and every
process name; as a user, other users' jobs are missing and their sockets
show `?`. Each snapshot records `as_root`, and a diff of a root snapshot
against a user one says so in a warning.

**Missing pieces** (no systemd, no dpkg, no Docker socket): a warning, and
that section is marked as not collected (`skipped` in the file). A diff
never compares a section that one side does not have, so a Docker daemon
that is down does not show every container as removed.

`--dry-run` collects everything and shows where the file would go, but
writes nothing.

## Naming snapshots

A name is optional: letters, digits, `.`, `_` and `-`, at most 64,
starting with a letter or digit. `list`, `diff`, `rm` and `help` are
subcommands, not names.

`diff` and `rm` find a snapshot by, in this order:

1. its full file name, with or without `.json`;
2. its name: for `diff` the latest snapshot with that name, for `rm` it
   must be the only one (otherwise give the file name);
3. a unique prefix of the file name, e.g. `20261214T09`.

Only the files listed in the snapshot folder are matched; a path such as
`../x` never reaches the filesystem.

## Diff

`tw snapshot diff` compares the latest snapshot with the machine now,
`diff A` compares A with now, `diff A B` compares two saved snapshots.
"Now" is collected in memory and never saved. Each section shows what was
added (+), removed (-) and changed (~).

## Example

```console
$ tw snapshot before-upgrade
✓ saved /home/you/.local/state/toolwright/snapshots/20261214T090000Z-before-upgrade.json
  kernel:     1
  ports:      4
  packages:   1712
  services:   96
  jobs:       12
  containers: 2
  mounts:     3
  users:      2
  as root:    no (run with sudo to see every crontab and process name)

$ sudo apt upgrade
...
$ tw snapshot diff before-upgrade
20261214T090000Z-before-upgrade.json → now
kernel: 0 added, 0 removed, 1 changed
  ~ kernel  6.1.0-18-amd64 → 6.1.0-21-amd64
packages: 1 added, 0 removed, 1 changed
  + linux-image-6.1.0-21-amd64  6.1.0-21
  ~ curl  7.88.1-10 → 7.88.1-10+deb12u5
3 change(s)

$ tw snapshot rm before-upgrade
Plan: delete snapshot 20261214T090000Z-before-upgrade.json
...
```

## JSON

- Save: `data` has `file`, `path`, `name`, `taken_at`, `as_root`, `counts`
  (items per collected section), `skipped` and `dry_run`.
- `list`: `data` has `dir` and `snapshots[]` (oldest first), each with
  `file`, `name`, `taken_at`, `as_root` and `size`.
- `diff`: `data` has `from` and `to` (`file`, empty for "now"; `name`,
  `taken_at`, `as_root`), `changes` (the total), `root_mismatch` and
  `sections[]`, each with `section`, `skipped` (not compared), `added[]`
  and `removed[]` (`key`, `value`) and `changed[]` (`key`, `from`, `to`).
- `rm`: the plan and its outcome, like every confirm flow.

## MCP

The `snapshot` tool takes `action` (`list`, the default, or `diff`) and,
for `diff`, `a` and `b` (same rules as above). It never saves or deletes a
snapshot; a diff against now is collected in memory only.

## Exit codes

0 on success, also when a section is skipped with a warning. 3 with
`diff --check` when anything changed (`check_failed`; the diff is still in
`data`). 1 when a named snapshot does not exist or there are none yet
(`not_found`). 2 for a bad name or an ambiguous reference. 5 when `rm`
needs a confirmation it cannot get (re-run with `--yes`).
