# tw config

Create, inspect and edit `~/.config/toolwright/config.toml`. Every command
works without a config file; the file only changes defaults.

```
tw config path
tw config show [--json]
tw config init [--dry-run] [--yes]
tw config edit
```

| Subcommand | What it does |
|---|---|
| `path` | print where the config file is (or would be) |
| `show` | print the effective config: the file merged over the defaults |
| `init` | write a commented default file; if one exists, it is backed up to `config.toml.bak` first, after confirmation |
| `edit` | open the file in `$VISUAL`, `$EDITOR`, or the first of `sensible-editor`, `editor`, `nano`, `vi`; creates it first if needed |

`--config <path>` (global) uses another file. A missing explicit file is a
usage error (exit 2); a missing default file just means defaults. Under
`sudo`, the file of the user who ran `sudo` is used, not root's.

## Settings (v1.0)

```toml
[general]
project_roots = ["~/projects"]   # used by tw repos and tw clean (node_modules)
color = "auto"                   # auto | always | never

[clean]
node_modules_older_than = "30d"
journal_keep = "7d"

[ssl]
domains = ["example.com"]        # used by tw ssl when no domains are given
warn_days = 14
```

## Settings (v1.1)

```toml
[mcp]
max_output = "32K"               # largest result of one tw mcp tool call (1K to 64M)
```

Durations accept `s`, `m`, `h`, `d` and `w`. Sizes accept `K`, `M`, `G`
and `T`.
