# tw proc

The processes using the most CPU or memory right now.

```
tw proc [query] [--sort cpu|mem] [--top 15] [--all] [--json|--plain]
tw proc kill <pid|name> [--force] [--dry-run] [--yes]
```

| Flag | Meaning |
|---|---|
| `--sort` | `cpu` (default) or `mem` (resident memory) |
| `--top` | how many processes to show (default 15) |
| `--all` | show every matching process, no `--top` limit |

**CPU% is measured now.** tw reads every process's CPU counters twice, half
a second apart (a spinner shows meanwhile), so a process that was busy an
hour ago but is idle now does not top the list. The scale is per CPU, as in
`top` and `docker stats`: 100% is one CPU fully busy, 200% two.

**Memory** is the resident set size (RSS); MEM% is RSS out of the total RAM.

**Query.** Matches the process name and its command line, ignoring case.
Best matches come first: the exact name, then a name containing the query,
then a command line containing it, then the query's letters in order (`ngx`
finds `nginx`). Within each group the list is sorted by `--sort`.

Every user's processes are listed (Linux shows them to everyone, unless
`/proc` is mounted with `hidepid`). Kernel threads have no command line and
show as `[name]`. tw leaves itself out.

To search for processes whose name is a subcommand's, such as a program
called `kill`, put `--` before the query: `tw proc -- kill`.

## Example

```console
$ tw proc --top 3
PID   USER      CPU%   RSS        MEM%  AGE  COMMAND
4242  you       187.4  812.0 MiB  5.1%  3h   node /home/you/projects/api/node_modules/.bin/next dev --port 3000 --…
911   postgres  2.0    64.0 MiB   0.4%  2d   postgres: checkpointer
77    root      0.5    0 B        0.0%  2d   [kswapd0]
```

## tw proc kill

Stops a process through the shared confirm flow: the plan is shown, then
`--dry-run` stops, `--yes` proceeds, and a terminal asks (a multi-select when
several processes match). Without a terminal and without `--yes`, nothing is
sent and the exit code is 5.

- **Target.** A PID, or a name that equals the process name (`comm`, at most
  15 characters) or the executable's base name **exactly**, with case. Fuzzy
  matching is only for listing: `tw proc kill node` never touches `nodemon`.
  Every process with that name is its own action. A path is refused.
- **Signal.** SIGTERM; `--force` sends SIGKILL. tw then waits up to 3 seconds
  and reports whether the process exited. One still running after SIGTERM is
  reported as failed, with a hint to retry with `--force`.
- **Never signalled** (shown in the plan as blocked): PID 1, kernel threads,
  tw itself, the processes that started tw (its parent shell, and under
  `sudo` also sudo and the shell behind it, so `tw proc kill zsh` can't close
  your own terminal), and zombies (already exited; only their parent can
  reap them). Apart from zombies these are the same guards as
  `tw ports kill`.
- **PID reuse.** Just before signalling, tw reads the process again. If its
  start time or its executable changed (it exited and the PID went to another
  program, or it exec'd something else), nothing is sent and the action fails
  with "now belongs to a different process". A process that has already gone
  counts as done; any other problem reading it is reported and nothing is
  sent.
- **Another user's process** fails with `permission_denied` (exit 4) and a
  hint to try sudo.
- `proc kill` is not available over MCP; the MCP `proc` tool only lists.
- Each signalled process is written to the audit log.

```console
$ tw proc kill sleep --dry-run
Plan: stop sleep (SIGTERM)
#  ACTION                                       TARGET     SIZE  STATUS
1  Send SIGTERM to sleep (pid 48211, user you)  pid 48211        ready
2  Send SIGTERM to sleep (pid 48230, user you)  pid 48230        ready
· dry run: nothing was changed
```

## JSON

`data` has `processes[]` (pid, ppid, user, uid, name, command (cut at 200
characters), state (R, S, D, Z, ...), cpu_percent, rss_bytes, mem_percent,
started), `matched` (matching processes before `--top`), `sort` and
`sample_ms`.

`tw proc kill --json`: `data` is the confirm outcome (plan, dry_run,
results). Action IDs are `proc.kill.pid-<pid>`, kind `kill`, target
`pid <pid>`.

## Exit codes

0 on success, 1 if `/proc` cannot be read, 2 for a bad flag.

`tw proc kill`: 0 when every chosen process exited (or nothing was runnable,
or a dry run); 1 when no process has that PID or name (`not_found`) or one
did not exit; 2 for a bad argument; 4 when signalling needs more privileges;
5 when aborted or confirmation is needed without a terminal and no `--yes`.
