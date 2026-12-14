# tw ports

List listening TCP/UDP sockets with the process, user and docker container
that own them, and safely stop whatever holds a port.

```
tw ports [port] [--all]
tw ports kill <port> [--force] [--dry-run] [--yes]
```

| Flag | Meaning |
|---|---|
| `--all` | also show established and other non-listening sockets (adds State and Remote columns) |
| `--force` | (`kill`) send SIGKILL instead of SIGTERM |

Processes of other users can't be inspected without root. Their sockets are
still listed, with `?` as the process, and a warning suggests `sudo`.

## Examples

```console
$ tw ports
PROTO  ADDRESS    PORT  PID  PROCESS   USER      CONTAINER
udp    0.0.0.0    53    300  dnsmasq   root      -
tcp    127.0.0.1  5432  200  postgres  postgres  -
tcp    0.0.0.0    8080  -    ?         root      web

$ tw ports kill 5432
Plan: stop what listens on port 5432 (SIGTERM)
#  ACTION                                          TARGET   SIZE  STATUS
1  Send SIGTERM to postgres (pid 200) on tcp/5432  pid 200        ready
? Send SIGTERM to postgres (pid 200) on tcp/5432? Yes
✓ Send SIGTERM to postgres (pid 200) on tcp/5432
```

## Safety

`tw ports kill` goes through the shared confirm flow: the plan is printed,
`--dry-run` stops there, and without `--yes` it asks first (or exits 5 when
there is no terminal to ask on). It never signals:

- PID 1, kernel threads, `tw` itself, or a parent of `tw` (the shell or `sudo` that started it; since v1.2)
- ports published by docker (it suggests `docker stop <container>` instead)
- processes it can't see (it suggests `sudo`)

Before signalling, it checks that the PID still belongs to the same process
(start time), so a PID reused between the plan and the confirmation is never
hit. After SIGTERM it waits up to 3 seconds and tells you to use `--force` if
the process is still running.

## JSON

`tw ports --json`: `data.sockets[]` has proto, address, port,
remote_address, remote_port, state, uid, user, pid (0 = unknown), process,
command and container. `data.hidden_processes` counts processes that were not
visible.

`tw ports kill --json`: `data` is the outcome: `plan` (tool, summary,
`actions[]` with id, kind, target, description, blocked), `dry_run` and
`results[]` (id, status, error).

## Exit codes

| Code | When |
|---|---|
| 0 | listed / signalled (or nothing runnable, or dry run) |
| 1 | nothing listens on the port (error code `not_found`), or the process survived |
| 2 | invalid port |
| 4 | not allowed to signal the process (try `sudo`) |
| 5 | aborted, or confirmation needed without a terminal and no `--yes` |
