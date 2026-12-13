package config

// Template is the commented file written by `tw config init`. Its values must
// match Default(); a test enforces that.
const Template = `# Toolwright configuration.
# Docs: https://github.com/shariffcc/toolwright/blob/main/docs/config.md
# Secrets are never stored here: reference them by environment variable name.

[general]
# Where tw repos / tw clean look for projects. Missing directories are skipped.
project_roots = ["~/projects", "~/code", "~/src"]
# auto: colors on a terminal, plain when piped. always | never also work.
color = "auto"

[clean]
# node_modules directories untouched for this long are offered for removal.
node_modules_older_than = "30d"
# journald logs older than this are vacuumed.
journal_keep = "7d"

[ssl]
# Checked by "tw ssl" when no domains are given on the command line.
domains = []
# Exit with code 3 if a certificate expires within this many days.
warn_days = 14

[mcp]
# Largest result one "tw mcp" tool call returns. Bigger results are cut
# (longest list first) and marked "truncated". Between 1K and 64M.
max_output = "32K"
`
