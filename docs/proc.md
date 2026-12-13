# tw proc

The processes using the most CPU or memory right now.

```
tw proc [query] [--sort cpu|mem] [--top 15] [--all] [--json|--plain]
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

`tw proc kill` (with confirmation) arrives in v1.3. To
search for processes whose name is a subcommand's, such as a program
called `kill`, put `--` before the query: `tw proc -- kill`.

## Example

```console
$ tw proc --top 3
PID   USER      CPU%   RSS        MEM%  AGE  COMMAND
4242  you       187.4  812.0 MiB  5.1%  3h   node /home/you/projects/api/node_modules/.bin/next dev --port 3000 --…
911   postgres  2.0    64.0 MiB   0.4%  2d   postgres: checkpointer
77    root      0.5    0 B        0.0%  2d   [kswapd0]
```

## JSON

`data` has `processes[]` (pid, ppid, user, uid, name, command (cut at 200
characters), state (R, S, D, Z, ...), cpu_percent, rss_bytes, mem_percent,
started), `matched` (matching processes before `--top`), `sort` and
`sample_ms`.

## Exit codes

0 on success, 1 if `/proc` cannot be read, 2 for a bad flag.
