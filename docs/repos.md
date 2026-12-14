# tw repos

Find every git repository under your project roots and show what needs
attention: uncommitted changes, unpushed commits, branches behind their
upstream, stashes, and how long ago the last commit was.

```
tw repos [dir...] [--dirty] [--fetch] [--depth 4]
tw repos pull [dir...] [--fetch] [--dry-run] [--yes]
tw repos prune [dir...] [--fetch] [--dry-run] [--yes]
```

Roots are the arguments, else `[general] project_roots` in the config
(default `~/projects`, `~/code`, `~/src`). The search goes `--depth` levels
below each root, does not descend into a repository it found, and skips
symlinks, hidden directories, `node_modules` and `vendor`.

| Flag | Meaning |
|---|---|
| `--dirty` | show only repos that need attention |
| `--fetch` | run `git fetch` in each repo first (uses the network; 4 at a time) |
| `--depth` | directory levels to search below each root (default 4) |

**Offline by default.** Ahead/behind counts come from the last fetched state
of the remote. Use `--fetch` to refresh them first.

**Fetching never hangs.** `git fetch` (and `git pull` in `tw repos pull`)
runs in its own session with no terminal and stdin from `/dev/null`, with
askpass programs disabled, so ssh can't stop to ask for a passphrase or a
host key: it fails, and the repo is reported with `fetch_error`. Each fetch
has a 60-second limit; when it runs out, git and the ssh it started are
killed.

**Git and the repo's own config.** tw runs git with
`-c core.fsmonitor=false`, so a repository's `.git/config` cannot make it
start a program that way. Other repo-local settings still apply, as they do
when you run git yourself: `git status` runs any `filter.*.clean` the repo
configures, and `--fetch`/`pull` use its remotes and `core.sshCommand`. Only scan folders you would run git in.

A repo needs attention when it is dirty (untracked files count), behind or
ahead of its upstream, has stashes, has no upstream, its upstream branch is
gone, its HEAD is detached, or git reported an error.

## Example

```console
$ tw repos
REPO  BRANCH      DIRTY      AHEAD  BEHIND  UNPUSHED  STASH  LAST COMMIT  STATUS
api   main        -          -      -       -         -      2d ago       ok
web   feat/login  3 (1 new)  2      -       2         1      5w ago       dirty, unpushed, stash
old   (detached)  -          -      4       -         -      1y ago       detached, behind
3 repo(s), 2 need attention
```

## tw repos pull

Runs `git pull --ff-only --no-rebase` in every repo that is clean, on a
branch and has an upstream, through the shared confirm flow (with a
multi-select on a terminal). Repos that are dirty, detached, have no
upstream, or have known diverged history are listed as blocked and never
touched. Each repo is checked again just before pulling; if it changed since
the preview, it is skipped with a reason. A pull that can't fast-forward fails
for that repo only; the others still run.

```console
$ tw repos pull --dry-run
Plan: fast-forward 1 of 2 repo(s)
#  ACTION                                   TARGET         SIZE  STATUS
1  git pull --ff-only in api (3 behind)     /home/you/api        ready
2  git pull --ff-only in web                /home/you/web        uncommitted changes (3 files): commit or stash first
```

## tw repos prune

Deletes local branches that are already merged into each repo's default
branch, through the shared confirm flow (a multi-select on a terminal).

- **Default branch:** what `origin/HEAD` points to (set by `git clone` or
  `git remote set-head origin --auto`), else a local `main`, else `master`.
  A repo with none of them is skipped with a warning.
- **Never deleted:** the current branch, the default branch, and
  `[repos] protected_branches` (default `main`, `master`, `develop`,
  `trunk`), nor a branch checked out in another worktree (`git worktree`).
  A merged branch that is current, protected or checked out elsewhere is
  shown blocked; the default branch is not listed.
- **Branches with no commits of their own** (pointing at the default
  branch's tip, such as one just created with `git branch idea`) are not
  merged work and are left out. A branch fast-forward merged at exactly the
  current tip looks the same, so it shows up once the default branch moves
  on.
- **Unmerged branches** are left alone. Those whose upstream is gone (the
  remote branch was deleted, typically after a merged pull request that was
  squashed or rebased) are shown blocked: "not merged: delete it yourself".
- Each branch is one action, deleted with `git branch -d`, never `-D`. Just
  before deleting, tw reads the repo again: a branch that got new commits or
  became current is skipped with the reason. `git branch -d` is the last
  guard: git refuses a branch that is not merged into its upstream (or, with
  no upstream, into the checked-out branch). If your local default branch is
  behind `origin`, pull it first, or git may refuse a branch tw found merged.
- **Offline:** it reads local refs only. `--fetch` runs a plain `git fetch`
  first (without `--prune`, so remote-tracking branches deleted on the remote
  only show as gone after you prune them yourself, e.g. `git fetch --prune`).
- Remote branches are never touched. Not available over MCP.

```console
$ tw repos prune ~/work --dry-run
Plan: delete 1 merged branch(es) in 1 repo(s)
#  ACTION                                                            TARGET                        SIZE  STATUS
1  git branch -d develop in api (merged into origin/main)            /home/you/work/api:develop          protected ([repos] protected_branches)
2  git branch -d fix/login in api (merged into origin/main)          /home/you/work/api:fix/login        ready
3  branch spike in api (upstream gone, not merged into origin/main)  /home/you/work/api:spike            not merged: delete it yourself
· dry run: nothing was changed
```

## JSON

`tw repos --json`: `data.repos[]` has path, name, branch, detached, head,
upstream, upstream_gone, dirty, untracked, ahead, behind, unpushed, stashes,
last_commit, needs_attention, reasons, fetch_error and error.
`data.counts` has total, dirty, needs_attention and errors (over every repo
found, including ones hidden by `--dirty`).

`tw repos pull --json` and `tw repos prune --json`: `data` is the confirm
outcome (plan, dry_run, results). Prune action IDs are
`repos.prune.<repo path>-<branch>` (lower-cased, other characters as `-`),
kind `exec`, target `<repo path>:<branch>`.

## Exit codes

| Code | When |
|---|---|
| 0 | scanned / pulled / pruned (or nothing runnable, or dry run) |
| 1 | a pull or a branch deletion failed |
| 5 | aborted, or confirmation needed without a terminal and no `--yes` |
