# tw history

Search your shell history across bash, zsh and fish, and pick a command.

```
tw history [query...] [--limit 50] [--shell bash|zsh|fish] [--list] [--copy] [--json|--plain]
```

| Flag | Meaning |
|---|---|
| `--limit` | at most this many commands (default 50; `0` = all) |
| `--shell` | only this shell's history (repeatable, or `bash,zsh`) |
| `--list` | print the list even on a terminal (no picker) |
| `--copy` | also put the command on the clipboard: the picked one, or without a picker the first one |

tw reads every history file it finds:

- **bash**: `$HISTFILE` or `~/.bash_history`. With timestamps (`#1700000000`
  lines, written when `HISTTIMEFORMAT` is set), everything up to the next
  timestamp is one command, so multi-line commands stay whole;
- **zsh**: `$ZDOTDIR/.zsh_history` or `~/.zsh_history`, and `~/.histfile`;
  both the extended format (`: <time>:<duration>;command`) and the plain one,
  with multi-line commands (a line ending in `\` continues) and non-ASCII
  text (zsh's "metafied" bytes are decoded);
- **fish**: `$XDG_DATA_HOME/fish/fish_history` or
  `~/.local/share/fish/fish_history` (`- cmd:` / `when:` entries; `\n` and
  `\\` are unescaped).

`$HISTFILE` is used when it is set in tw's environment (shells usually do
not export it); its format is recognized from its content. Under sudo, the
history of the user who ran sudo is read, from the default locations.

The commands are **deduplicated** (the latest occurrence is kept) and shown
**newest first**. Commands from files without timestamps (plain bash or zsh)
come after every timed one, in file order (later is newer).

**Query.** Every word must match, case-insensitively. Commands that contain
each word come first; then commands where a word only matches with its
letters in order (`dcp` finds `docker compose ps`). Both groups stay newest
first.

**Secrets.** Every command is redacted before anything else happens, with
the patterns `tw env` blocks commits on: AWS access keys
(and `aws_secret_access_key=` values), GitHub, Slack, Google and Stripe
keys, and private key headers. Each match becomes `[redacted]`. The list, the
picker, `--copy`, `--json` and the search all see only the redacted text,
so picking such a command gives you the redacted version (and a query
cannot find a secret). Looser rules (`password=`, `Bearer`, URL query
strings) are not applied here, so ordinary commands come back exactly as
typed; MCP and the audit log use them, and history is never sent over MCP.
Redaction is best-effort: it catches well-known formats, not every secret.

## Picker

When stdin and stderr are a terminal (and not `--json` or `--list`), a
picker opens on stderr (type `/` to filter further, Enter to choose,
Ctrl-C to cancel). Only the chosen command goes to stdout, followed by a newline,
so you can use it in a command substitution:

```console
$ $(tw history docker logs)        # pick, then run it
$ tw history ssh --copy            # pick, print and copy it
```

stdout is not checked on purpose: in `$(tw history …)` it is a pipe. To pipe
the list itself while on a terminal (`tw history | grep …`), add `--list`.

Without a terminal, tw prints the list, one command per line (a multi-line
command is shown on one line with `⏎`).

**--copy** uses `wl-copy` (when `WAYLAND_DISPLAY` is set), then `xclip` or
`xsel` (when `DISPLAY` is set), whichever is installed. The text goes to the
tool's stdin, never as an argument (arguments are visible to every user in
`ps`). Without a clipboard tool or a graphical session it is a warning.

## Example

```console
$ tw history docker --list --limit 3
docker compose logs -f web
docker login -u bot -p [redacted] ghcr.io
for c in $(docker ps -q); do⏎   docker restart $c⏎ done
· showing 3 of 4; use --limit to see more
```

## JSON

`data` has `query`, `matched` (commands that match, before `--limit`),
`entries[]` (command, shell, time when known, `redacted: true` when
something was hidden; newest first; multi-line commands keep their
newlines), `sources[]` (shell, path, entries read from it) and
`copied_with` (with `--copy`). `--json` never opens the picker.

## Exit codes

0, also when no history file exists (a warning). 2 for a bad `--limit` or
`--shell`. 5 when the picker is cancelled.

`tw history` is never exposed through MCP: history can hold secrets.
