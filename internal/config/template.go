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
# Trash items deleted longer ago than this are emptied by
# "tw clean --only trash" (trash is never part of a plain "tw clean").
trash_older_than = "30d"

[ssl]
# Checked by "tw ssl" when no domains are given on the command line.
domains = []
# Exit with code 3 if a certificate expires within this many days.
warn_days = 14

[mcp]
# Largest result one "tw mcp" tool call returns. Bigger results are cut
# (longest list first) and marked "truncated". Between 1K and 64M.
max_output = "32K"
# Extra folders whose files the MCP logs tool may read (besides /var/log).
logs_allow = []
# Let the MCP http and dns tools reach loopback, private (LAN), link-local
# (e.g. cloud metadata at 169.254.169.254) and unspecified addresses.
allow_private_targets = false

[repos]
# Branches "tw repos prune" never deletes.
protected_branches = ["main", "master", "develop", "trunk"]

[net]
# Where "tw net" asks for your public IPv4 / IPv6 address ("" turns it off).
public_ip_url = "https://api.ipify.org"
public_ip6_url = "https://api6.ipify.org"
# host:port targets timed as a TCP connect (no ICMP, so no root needed).
latency_targets = ["1.1.1.1:443", "8.8.8.8:443"]

[dns]
# Resolvers "tw dns" compares, as IP or IP:port. Empty = the built-in list
# of public resolvers. The system resolver is always added.
resolvers = []

[share]
# How long "tw share" serves before it stops by itself.
expire = "10m"
# Where "tw share --receive" stores uploads.
receive_dir = "~/Downloads/tw-share"
# Largest file "tw share --receive" accepts.
max_size = "2G"

[dupes]
# "tw dupes" ignores files smaller than this.
min_size = "1M"
`
