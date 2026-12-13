# tw clean

One-shot, safe cleanup with an itemized preview and the estimated space each
item frees. Nothing runs until you confirm (or pass `--yes`).

```
tw clean [--only apt,docker] [--skip kernels] [--older-than 30d] [--dry-run] [--yes]
```

| Flag | Meaning |
|---|---|
| `--only` | clean only these categories (comma-separated) |
| `--skip` | leave out these categories |
| `--older-than` | age for `node_modules` (overrides `[clean] node_modules_older_than`) |

## Categories

| Category | What | How | Needs root |
|---|---|---|---|
| `apt` | downloaded package files in `/var/cache/apt/archives` | `apt-get clean` | yes |
| `packages` | orphaned packages, as listed by `apt-get -s autoremove` | `apt-get autoremove` | yes |
| `kernels` | old kernels from the same apt list | `apt-get autoremove` | yes |
| `journal` | journald logs older than `[clean] journal_keep` (7d) | `journalctl --vacuum-time` | yes |
| `snaps` | disabled old snap revisions | `snap remove <name> --revision=<n>` | yes |
| `docker` | stopped containers, dangling images, build cache; unused volumes only with `[clean] docker_volumes = true` | Docker API prune | no (docker socket access) |
| `node_modules` | `node_modules` untouched for 30 days under `[general] project_roots` (hidden folders like `~/.nvm` are never searched) | delete | no |
| `caches` | `~/.npm/_cacache`, `~/.cache/pnpm`, `~/.local/share/pnpm/store`, `~/.cache/yarn`, `~/.cache/go-build`, `~/.cache/pip` | delete | no |

**Kernels and packages are apt's decision.** Toolwright never picks packages
itself: it shows apt's own autoremove list, so apt's rules protect the running
and newest kernels. With both categories selected it runs `apt-get
autoremove`; with only one (for example `--skip kernels`), it runs `apt-get
remove` with exactly apt's list for that category. Just before running, the
list is read again, and `apt-get remove` is simulated with the same
arguments; if apt would remove anything that wasn't previewed (for example a
package depending on one in the list), the action is refused.

**Root.** Without `sudo`, system items are shown in the plan as blocked
("needs sudo"), and `tw clean` tells you exactly which command to run, for
example `sudo tw clean --only apt,journal`. Under `sudo`, user items (caches,
`node_modules`) still belong to the user who ran `sudo`, not root.

**Docker volumes.** Only with `[clean] docker_volumes = true`, and only on
Docker 23+ (API 1.42+), where a prune keeps named volumes. On older daemons
it refuses, because there a prune would also delete named volumes (databases).

**Deletes.** `node_modules` and caches are checked again right before
deleting: the path must still be a real directory with no symlink in it, no
drive or share mounted inside, no parent another user could replace (checked under sudo), and a
`node_modules` must still be older than the age limit.

Categories whose tool is missing (no `snap`, no `journalctl`) or where docker
is unreachable are skipped with a warning.

## Example

```console
$ tw clean --dry-run
· needs root: journal (run `sudo tw clean --only journal`)
Plan: clean up journal, docker, caches
#  ACTION                                                          TARGET                           SIZE       STATUS
1  Delete journal logs older than 7d (frees up to the size shown)  journalctl --vacuum-time=7d      8.0 MiB    needs sudo
2  Remove 4 stopped docker container(s)                            docker container prune                      ready
3  Remove 25 dangling (untagged, unused) docker image(s)           docker image prune               1.6 GiB    ready
4  Remove unused docker build cache (frees up to the size shown)   docker builder prune             3.3 GiB    ready
5  Delete the npm cache (~/.npm/_cacache)                          /home/you/.npm/_cacache          676.7 MiB  ready
6  Delete the Go build cache (~/.cache/go-build)                   /home/you/.cache/go-build        651.8 MiB  ready
Estimated space freed: 6.2 GiB
· dry run: nothing was changed
```

On a terminal, without `--yes`, you get a multi-select to choose which items
to run. Without a terminal and without `--yes`, it refuses with exit 5.
Every executed action is written to the audit log in
`~/.local/state/toolwright/`.

## JSON

`data` is the confirm outcome: `plan` (tool, summary, `actions[]` with id,
kind, target, description, bytes, blocked), `dry_run`, `results[]` (id,
status, error, bytes) and `freed_bytes`.

## Exit codes

| Code | When |
|---|---|
| 0 | cleaned (or nothing to do, or dry run) |
| 1 | an action failed (the others still ran) |
| 2 | unknown category or bad `--older-than` |
| 4 | a system item was run without root |
| 5 | aborted, or confirmation needed without a terminal and no `--yes` |
