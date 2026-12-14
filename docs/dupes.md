# tw dupes

Find duplicate files under a folder, grouped and sorted by wasted space.
With `--delete` you pick extra copies to remove; nothing is ever deleted
without that pick.

```
tw dupes [dir] [--min-size 1M] [--delete] [--dry-run]
```

`dir` defaults to your home directory (under `sudo`, the home of the user who
ran `sudo`).

| Flag | Meaning |
|---|---|
| `--min-size` | ignore files smaller than this (default `[dupes] min_size`, `1M`) |
| `--delete` | offer the extra copies for deletion in an interactive picker |

## How files are compared

1. Same size (empty files are ignored).
2. Same SHA-256 of the first 64 KiB.
3. Same SHA-256 of the whole file.

Most files are never read past step 1 or 2. Hashing runs in parallel with a
bounded number of workers, with a spinner on a terminal.

Scan rules are the same as `tw disk`: the scan stays on one filesystem
(mounted drives and bind mounts are skipped), never follows symlinks, and
skips `.git`, `node_modules` and Trash folders (any `.local/share/Trash`,
so `sudo tw dupes /home` skips every user's, plus `.Trash` and
`.Trash-<uid>`). A trashed file keeps its old modification time, so it would
often be picked as the copy to keep while the live copy is offered for
deletion; emptying the Trash later would then lose the file. Hard links to the same file are one file, not duplicates.
Files that cannot be read are counted and skipped.

## Which copy is kept

In each group, the copy to keep is the one with the **oldest modification
time**, then the **shortest path**, then the first **alphabetically**. It is
listed first and marked `keep`, and it is never offered for deletion.

## Deleting

`tw dupes` only lists. `tw dupes --delete` goes through the usual confirm
flow, with every extra copy as an **opt-in** action:

- On a terminal you get a picker that starts empty; only the copies you
  pick are deleted.
- `--yes` deletes nothing (it never runs opt-in actions) and says so.
  Without a terminal, nothing is deleted either.
- `--dry-run` shows the plan and changes nothing.

Right before each delete, tw hashes the file again. The kept copy is
hashed again once per group; before each further delete in that group it
must still have the same inode, size and modification time (otherwise it
is hashed again). If
either changed since the scan (content, or the file itself: a different
inode now at that path, for example because a folder was swapped for a
symlink), is no longer a regular file, or the kept copy is gone, that copy
is not deleted. Control characters in file names are shown as `\xNN`
escapes. The kept copy is never in the plan, so the
last copy of a group is never deleted. Each delete removes one file (never a
folder) and is written to the audit log in `~/.local/state/toolwright/`.

`tw dupes` is not available over MCP.

## Example

```console
$ tw dupes
~ · 3 extra copies in 2 groups · 7.5 MiB wasted
Keep rule: oldest modification time, then shortest path, then alphabetical

3 copies of 3.0 MiB · 6.0 MiB wasted
COPY   PATH                       MODIFIED
keep   ~/Pictures/2024/beach.jpg  2024-07-14 16:20
extra  ~/Downloads/beach.jpg      2026-12-14 18:47
extra  ~/Downloads/beach (1).jpg  2026-12-14 18:47

2 copies of 1.5 MiB · 1.5 MiB wasted
COPY   PATH                    MODIFIED
keep   ~/Downloads/report.pdf  2025-01-03 09:12
extra  ~/Desktop/report.pdf    2026-12-14 18:47
```

## JSON

Without `--delete`, `data` is the report: `dir`, `home`, `min_size`,
`keep_rule`, `groups[]` (`size` per copy, `sha256`, `wasted_bytes`,
`files[]` with `path`, `mtime`, `keep`; the kept copy first), sorted by
wasted space, plus `files_scanned`, `duplicate_files`, `wasted_bytes` and
`errors`.

With `--delete`, `data` is the confirm outcome (see `tw clean`): the plan's
actions have IDs like `dupes.delete.home-you-downloads-beach.jpg`, the
copy's path as target, and `opt_in: true`.

## Exit codes

| Code | When |
|---|---|
| 0 | listed, or nothing deleted (dry run, `--yes`, no terminal) |
| 1 | a picked delete failed or was refused (the others still ran) |
| 2 | bad `--min-size`, or `dir` missing or not a directory |
| 5 | aborted at the picker, or nothing picked |
