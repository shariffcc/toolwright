# tw logs

The last lines of log files and systemd units, side by side and in time
order; `-f` keeps following them.

```
tw logs <source...> [-n 50] [-f] [--grep <regexp>] [--since 1h] [--level err] [--user] [--json|--plain]
```

| Flag | Meaning |
|---|---|
| `-n, --lines` | last lines per source (default 50) |
| `-f, --follow` | keep printing new lines until Ctrl-C |
| `--grep` | only lines matching this regular expression ([Go syntax](https://pkg.go.dev/regexp/syntax), case-sensitive; `(?i)` for any case) |
| `--since` | only lines newer than this: `30m`, `1h`, `2d`, `1w` |
| `--level` | only this priority and worse: `emerg`, `alert`, `crit`, `err` (or `error`), `warning` (or `warn`), `notice`, `info`, `debug` |
| `--user` | units are your user services (`systemctl --user`) |

**Sources.** Only regular files are read: a directory, a FIFO or a device
is a `usage` error (a FIFO is opened without waiting for a writer, so it
never hangs). `unit:nginx` is always a systemd unit. A path with a `/`, or a
name that exists as a file, is a file. Any other name is a unit, so
`tw logs nginx /var/log/syslog` reads both. Files are shown by their base
name when it is unique, units by their name.

**Merged by time.** tw reads a timestamp from the start of each file line:
RFC 3339 / ISO 8601 (`2026-12-13T13:17:43.250+01:00`, or with a space, a
comma, or no zone), `2026/12/13 13:17:43` (Go, nginx `error.log`), syslog
`Dec 13 13:17:43` (this year, or last year if that would be in the
future) and, anywhere in the first 80 characters, the access-log form
`[13/Dec/2026:13:17:43 +0000]`. Times without a zone are local time. A line
without a timestamp (a stack trace's next lines) stays with the line before
it. Journal entries always have a time, and tw prints it in front of them.

**Filters come first.** `-n 20 --grep timeout` gives the last 20 lines that
match, not the matches among the last 20 lines.

- `--since` is passed to journalctl. For files, the search goes back from
  the end and stops at the first line older than `--since` (logs are
  written in order). Lines without a timestamp are kept.
- `--level` is the journal priority for units. Files have no priority, so
  tw guesses from whole words in the line, in any case:
  `emerg`/`alert`/`crit`/`critical`/`fatal`/`panic` are crit, `err`/`error`
  are err, `warn`/`warning` are warning, and a line with none of them is
  left out by `--level`. It is a guess: `GET /error-page` counts as an error.
- `--grep` is applied by tw for units too, so the syntax is the same
  everywhere. For a unit, tw searches its last 10,000 entries.

**Follow.** Files are followed by name, like `tail -F`. When a file is
rotated (renamed, and a new file appears), tw reads the rest of the old one
and then the new one from the start. When a file is truncated, it is read
again from the start. Files are checked 4 times a second. Units are
followed with `journalctl -f -o json`, from just after the last entry shown.
Ctrl-C stops and exits 0.

**Permissions.** The system journal needs root or the `adm` or
`systemd-journal` group. Without it, a system unit is `permission_denied`
with the fix (journalctl itself would silently show nothing). Your own
user units (`--user`) are always readable. Most files in `/var/log` are
readable by root and the `adm` group. An unreadable file is
`permission_denied`, and the other sources are still shown.

**Without systemd** (containers, WSL) units are skipped with a warning and
files still work. **Under sudo**, `--user` means the units of the user who
ran sudo.

## Example

```console
$ tw logs /srv/app/app.log nginx --since 1h
app.log | 2026-12-13T09:00:00Z started on :8080
nginx   | 2026-12-13 09:01:00  Started nginx.service - A high performance web server.
app.log | 2026-12-13T09:05:00Z level=error msg="db timeout"
app.log |     at db.Query (db.go:42)
nginx   | 2026-12-13 09:06:00  upstream timed out (110: Connection timed out)
```

In a terminal each source's name has its own color. Error lines are red
and warnings yellow.

## JSON

Without `--follow`, `data` has `sources[]` and `entries[]`:

- each source has name, kind (`file` or `unit`), path or unit, user (for
  `--user` units), lines (how many entries it gave) and error (why it could
  not be read);
- each entry has time (absent when the line has none), source, level
  (journal priority name, or the keyword guess for files; absent when
  unknown) and message (for files, the whole line). Entries are oldest
  first.

**`--json --follow` is the one exception to the envelope.** It prints one
JSON object per line (NDJSON), an entry as above, first the last lines and
then each new one. Warnings go to stderr. An error before following starts
(a missing file, no permission) is the usual envelope.

```console
$ tw logs -f --json nginx
{"time":"2026-12-13T09:01:00Z","source":"nginx","level":"info","message":"Started nginx.service - A high performance web server."}
```

## MCP

The `logs` tool takes `sources`, `lines` (at most 200), `grep`, `since`,
`level` and `user`. It never follows. It reads units, and only files whose
real path (symlinks resolved) is under `/var/log` or a folder in
`[mcp] logs_allow`. Anything else is a `usage` error. A symlink in an
allowed folder that points outside it is refused. The check is made again
on the opened file itself (its path in `/proc/self/fd`), so swapping a
folder for a symlink between the check and the read does not get around
it. At most 200 lines are returned, and only the last 16 MiB of each file
are searched (a warning says so when that cut the search short).

## Exit codes

0 when every source was read, and when systemd is missing (with a warning).
1 when a file does not exist (`not_found`). 2 for a bad flag, regexp,
duration, level or unit name. 4 when a file or the system journal cannot be
read (`permission_denied`). The readable sources are still shown.
