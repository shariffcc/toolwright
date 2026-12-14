# tw save, tw run, tw saved

Bookmark long commands under a short name, with placeholders, and run them
later.

```
tw save <name> "<command>" [--description <text>]
tw run <name> [key=value...] [--dry-run] [--json]
tw saved [--json|--plain]
tw saved rm <name> [--dry-run] [--yes]
```

| Flag | Meaning |
|---|---|
| `--description` | (save) what the command does; when replacing, the old description is kept unless you give a new one |
| `--dry-run` | (save, saved rm) show the plan, change nothing; (run) print the resolved command, run nothing |
| `--yes` | (save, saved rm) replace or remove without asking |

The commands live in `~/.config/toolwright/commands.toml` (`$XDG_CONFIG_HOME`
is respected; under sudo, the sudo user's file, owned by them). The file is
mode 0600 and is always written atomically: a new temp file in the same
folder, flushed to disk, then renamed over the old one. The old file is
never truncated or rewritten in place.

A name is letters, digits, `-` and `_` (at most 64 characters).
**Replacing** an existing name goes through the confirm flow and shows the
old and the new command; `--dry-run` shows it and changes nothing, and
without a terminal you need `--yes`. Saving a new name asks nothing.
`tw saved rm` always goes through the confirm flow.

## Placeholders

`{name}` is a value you must give; `{name:default}` has a default. A
placeholder name starts with a letter or `_`, then letters, digits, `-` or
`_`. A default cannot contain `}` or a newline (the first `}` ends the
placeholder). The same name used twice gets the same value.

```console
$ tw save deploy "ssh {host} 'cd app && git pull'" --description "pull the app"
✓ saved deploy; run it with: tw run deploy host=...
$ tw save logs "journalctl -u {unit:nginx} -n {lines:50} --no-pager"
$ tw run deploy host=prod
· $ ssh prod 'cd app && git pull'
Already up to date.
$ tw run deploy
tw: missing value(s): host=...; usage: tw run deploy host=...
$ tw saved
NAME    COMMAND                                              PLACEHOLDERS          DESCRIPTION
deploy  ssh {host} 'cd app && git pull'                      host                  pull the app
logs    journalctl -u {unit:nginx} -n {lines:50} --no-pager  unit=nginx, lines=50  -
```

These are **not** placeholders, so they pass through unchanged: `${HOME}`
and other shell variables, `{}` (as in `find -exec`), `{a,b}` and `{1..3}`
(brace expansion), `{{.Names}}` and anything inside `{{...}}` (docker, Go
and Jinja templates), `{ print }` (a space after the brace), and anything in
a `#` comment. As in the shell, `#` starts a comment only at the start of a
word: in `$(pwd)#{x}` or `a\ #{x}` it does not. Outside quotes, `\{name}` is a literal `{name}`.

## How values are kept safe

A value is **never parsed by the shell**. tw never pastes it into the
command text. The values are passed as separate arguments, and tw runs

```
/bin/sh -c -- '__tw_1="${1}"; __tw_2="${2}"
<template with "${__tw_1}", "${__tw_2}"…>' tw <value1> <value2>…
```

The first line copies the values into variables, and each placeholder
becomes its variable, which expands to exactly the value, as one argument:
`'; rm -rf ~; '`, `$(...)`, backticks, `*`, newlines and spaces all arrive
literally. A placeholder outside quotes becomes `"${__tw_1}"`; inside
double quotes it becomes `${__tw_1}` (the quotes around it already protect
it). Variables rather than `$1` directly, because `$1` means something else
inside a shell function or after `set --` or `shift`: in
`f() { rm -rf {dir}/cache; }; f` it would be the function's empty argument.
The `--` stops `sh` from reading a template that starts with `-` or `+` as
its own options. At the top of the template, `$1`, `$2`… and `$@` written
yourself still refer to the values, and `$0` is `tw`; don't assign to
`__tw_` variables yourself. Because of the added first line, a line number
in a shell error message is one higher than in your template.

For that to hold, tw reads the template's quoting when you save it (and
again before each run, since the file can be edited by hand) and **refuses**
a placeholder where `${1}` would not expand to the plain value:

- **inside single quotes** (`'cd {dir}'`): the shell would pass `${1}`
  literally. Use double quotes: `"cd {dir}"`. If it is not meant as a
  placeholder (e.g. `awk '{print}'` or `jq '{name:.x}'`), add a space after
  the brace: `'{ print }'`, `'{ name: .x }'`;
- inside `$'...'`, and **anywhere after** a `$'...'` string: Debian's
  `/bin/sh` (dash) and bash disagree on where such a string ends;
- inside backticks: use `$(...)` instead (which is fine, also inside
  double quotes);
- inside `${...}` and inside `$((...))` (arithmetic would evaluate the
  value as an expression);
- anywhere after a `<<` heredoc (its body is not parsed like a command);
- anywhere after a `case` inside `$(...)` (its `pattern)` lines confuse
  the matching of parentheses);
- anywhere after `[[`, `((`, `let` or `$[`: where `/bin/sh` is bash (not on
  Debian or Ubuntu, where it is dash), these evaluate a value as
  arithmetic, and bash arithmetic can run commands (`a[$(...)]`). A single
  `[ ... ]` is fine.

These rules are conservative on purpose: when tw cannot be sure how the
shell reads the spot, it refuses rather than guesses. A `$((` directly
followed by a subshell (`$((cd x) )`) is read as arithmetic; write `$( (`.
Templates always run with `/bin/sh`, not your login shell, so bash-only
syntax (`[[ ]]`, arrays) is not available; use `bash -c '...'` inside the
template if you need it.

**What tw cannot protect.** The value reaches the program as one literal
argument; what the program does with it is up to the program:

- **ssh parses the remote command a second time.** In
  `tw save x "ssh {host} \"cd {dir} && make\""`, the remote shell parses
  `cd <dir> && make` again, so a `dir` value like `x; rm -rf ~` runs on
  the remote host. Never put an unchecked value in a remote command (the
  same goes for `bash -c`, `eval`, `su -c`, `docker exec … sh -c` and
  `xargs sh -c`).
- Where `/bin/sh` is bash, other bash-only spots that evaluate arithmetic
  (an array subscript such as `arr[{i}]=x`, `declare -i`) are not detected.
- A value starting with `-` can be read as an option (e.g.
  `host=-oProxyCommand=…` for ssh). Put `--` before it where the program
  supports it: `ssh -- {host}`.

## tw run

`tw run` prints the resolved command to stderr (each value shell-quoted for
display; that text is only shown, never run), then runs it with your
terminal attached (stdin, stdout and stderr) and **exits with the
command's own exit status** (a command killed by a signal gives 128 +
the signal number, like a shell). Ctrl-C goes to the command; tw waits for
it to finish. Each run is recorded in the audit log with the name and exit
status, never the values.

`--dry-run` prints the resolved command to stdout and runs nothing.

`--json` runs the command with its output captured instead of on the
terminal: `stdout` and `stderr` (the first 1 MiB of each; `stdout_truncated`
/ `stderr_truncated` say when more was dropped; bytes that are not UTF-8
become U+FFFD).

## JSON

`tw save` (new name): `data` has `name`, `command`, `description`,
`params[]`, `path`, `created` (false with `--dry-run`), `unchanged` (true
when the same command was already saved) and `dry_run`. Replacing an
existing name returns the confirm outcome (`plan`, `results`), like every
confirm flow; the action ID is `save.replace.<name>`.

`tw run`: `data` has `name`, `command` (the display form), `script` (what
`sh -c` runs), `args[]` (the values, in `$1`, `$2`… order), `dry_run`, and
when it ran: `exit_code`, `stdout`, `stderr`, `stdout_truncated`,
`stderr_truncated`. The envelope is `ok: true` whenever tw could start the
command; the command's own result is `exit_code` (which is also tw's exit
status).

`tw saved`: `data` has `path` and `commands[]` (name, command, description,
created, updated, `params[]` with name, default and has_default).

`tw saved rm`: the confirm outcome; the action ID is `saved.rm.<name>`.

## Exit codes

`tw run`: the command's own exit status; 2 for a missing or unknown value
or a template tw refuses; 1 when the name is not saved (`not_found`) or the
shell could not be started.

`tw save` / `tw saved rm`: 0 on success (and for `--dry-run`); 2 for a bad
name or a refused template; 1 when `saved rm` names nothing saved; 5 when
the confirmation was declined or needed but not possible (no terminal, no
`--yes`).

None of these commands is exposed through MCP.
