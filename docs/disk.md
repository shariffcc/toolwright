# tw disk

Find what is using disk space: the largest directories under a path, known
space hogs anywhere below it, and how much the system categories use. On a
terminal you can then pick directories to delete.

```
tw disk [path] [--top 10] [--min-size 100M] [--older-than 30d]
```

`path` defaults to your home directory (under `sudo`, the home of the user who
ran `sudo`).

| Flag | Meaning |
|---|---|
| `--top` | entries per list (default 10) |
| `--min-size` | hide entries smaller than this (`500K`, `100M`, `2G`) |
| `--older-than` | only show space hogs unchanged for this long (`30d`, `2w`) |

## What it finds

- **Largest directories:** the direct subdirectories of `path`, biggest first.
- **Space hogs**, anywhere below `path` (once a hog is found, the scan doesn't
  look inside it):
  - `node_modules`, `.next`, `.nuxt`, `__pycache__`, `.venv`
  - `dist` next to a `package.json`, `pyproject.toml` or `setup.py`, and
    `target` next to a `Cargo.toml`, `pom.xml` or `build.sbt` (a plain folder
    called `dist` or `target` is left alone)
  - `~/.cache`, `~/.npm`, `~/.pnpm-store`, `~/.yarn`, `~/.cache/go-build`
- **System:** docker, journal logs, apt cache and old snap revisions, each
  with the `tw clean --only <category>` command that cleans it. The docker
  size is what `tw clean` would free (stopped containers and dangling
  images); the detail line also shows build cache and unused volumes, which
  tw reports but never removes. `tw disk` never deletes these: each thing has
  exactly one delete path.

## Scan rules

Sizes are allocated space, like `du` (hard-linked files are counted once). The
scan stays on one filesystem (it never crosses into other mounts), never
follows symlinks, runs in parallel, and skips unreadable directories (their
count is shown, with a hint to use `sudo`).

## Deleting

On a terminal (and without `--json`), after the report you get a multi-select
of the hogs and largest directories, with nothing picked. Pick the ones to
delete, then confirm the plan. Pressing enter with nothing picked, or Esc,
ends without changes.

- Nothing is deleted without that selection and the final yes/no. For
  `tw disk`, `--yes` is ignored: the final question is always asked. Without a
  terminal, `tw disk` only reports.
- `--dry-run` shows the plan for the selection and stops.
- Only paths from the report can be deleted, and never `/`, the scanned
  directory itself, your home directory or anything containing it.
- Inside your home, any listed directory can be deleted. Outside it, only
  space hogs can (for example `node_modules` on a data disk), and system
  directories (`/usr`, `/etc`, `/var`, `/boot`, `/root`, ...), top-level
  directories and mount points (`/home/<user>`, `/mnt/<disk>`, `/media/...`,
  `/opt`, `/srv`, `/tmp/<dir>`) are always refused. System data is cleaned
  with `tw clean`.
- Picking a directory and something inside it deletes only the outer one.
- Right before deleting, each path is checked again. It is skipped if it now
  goes through a symlink, is no longer a directory, has a drive or share
  mounted inside it, or (under sudo) has a parent directory another user could replace.

## Example

```console
$ tw disk
/home/you · 120.0 GiB in 812345 files
DIRECTORY   SIZE      FILES
~/projects  60.0 GiB  500000
~/.cache    12.0 GiB  90000

Space hogs (top 2 of 5) · 6.0 GiB
KIND          PATH                         SIZE       UNCHANGED
node_modules  ~/projects/web/node_modules  900.0 MiB  6w
target        ~/projects/cli/target        3.0 GiB    3d

System (clean with tw clean)
CATEGORY  SIZE     CLEAN WITH
docker    7.0 GiB  tw clean --only docker
snaps     -        snap not found
3 entries could not be read (try sudo)
```

## JSON

`data` has path, home, total_bytes, files, errors, `largest[]` (path, bytes,
files, newest_mtime), `hogs[]` (kind, path, bytes, files, newest_mtime,
age_seconds), hogs_count and hogs_bytes (all hogs, before `--top`), and
`system[]` (category, bytes, available, detail, hint). With `--json`, nothing
is ever deleted.

## Exit codes

| Code | When |
|---|---|
| 0 | scanned (and deleted what was chosen, or nothing chosen) |
| 1 | the path can't be scanned, or a delete failed |
| 2 | bad flag value |
| 5 | aborted at the confirmation |
