# tw service

Which systemd services are broken, and why one of them is.

```
tw service [name] [--user] [--all] [--json|--plain]
```

| Flag | Meaning |
|---|---|
| `--user` | your user services (`systemctl --user`) instead of the system's |
| `--all` | list every service, not only those with problems (not with a name) |

**Without a name** tw lists the services that need attention:

- **failed**: the service stopped with an error and is not running;
- **restarting**: it exited and systemd is waiting to start it again
  (`activating/auto-restart`), so it is probably crash-looping;
- **many restarts**: systemd restarted it more than 3 times since it was
  last started by hand or at boot.

All services are read with one `systemctl show` call. A unit that something
refers to but that has no unit file is left out.

**With a name** (e.g. `nginx` or `nginx.service`; not a pattern such as
`ssh*`, which systemctl would expand) tw shows that service's
state, last result, since when, main PID, restart count, memory and its last
10 log lines. Reading the system journal needs root or the `adm` or
`systemd-journal` group; without it tw shows the state and a warning with
the fix. Your own user services' logs are readable without it: journald
keeps a journal per user (checked on Debian 12 and Ubuntu 24.04, with the
default volatile journal).

**Under sudo**, `--user` means the services of the user who ran sudo (tw
asks their manager through `--machine=<user>@.host`), not root's. As root
without sudo, `--user` is an error.

## Example

```console
$ tw service
SERVICE         STATE                    RESTARTS  MEMORY    DESCRIPTION
backup.service  failed/failed            0         -         Nightly backup
worker.service  activating/auto-restart  7         48.0 MiB  Queue worker
· 42 system services: 1 failed, 1 restarting
tw: 1 failed service(s)

$ sudo tw service backup
backup.service
  description: Nightly backup
  state:       failed/failed
  result:      exit-code
  since:       2026-12-13 03:00:05
  restarts:    0
  memory:      -

2026-12-13 03:00:04  Starting backup...
2026-12-13 03:00:05  rsync: connection refused
tw: backup.service has failed
```

Error and warning log lines are colored in a terminal.

## JSON

The list: `data` has `scope` (`system` or `user`), `available` (false
without systemd), `total`, `failed`, `restarting` and `units[]`.

One service: `data` has `scope`, `unit` and `logs[]` (time, unit,
identifier, pid, priority 0 emerg … 7 debug, message; oldest first; empty
when the journal is not readable).

Each unit has name, description, load, active, sub, result, restarts,
main_pid (0 when not running), memory_bytes (null when systemd does not
track it), since (last state change) and problem (`failed`, `restarting`,
`many_restarts`, or absent).

## Exit codes

0 when no service has failed (restarting ones are a warning only) and when
systemd is not running (with a warning). 3 when a listed service has
failed, or the named one has. 1 when the named service does not exist
(`not_found`). 2 for a bad flag or name.

With exit 3 the report is still in `data`; the envelope has `ok: false`
and `error.code` `check_failed`, and over MCP the result is an error.
