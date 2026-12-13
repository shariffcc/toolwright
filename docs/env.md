# tw env

Keep `.env` files in line with `.env.example` and catch secrets before they
are committed. Exit code 3 on problems, so it works in CI and as a git hook.

```
tw env [dir] [--quiet] [--json]
tw env hook install [dir] [--dry-run] [--yes]
```

`dir` defaults to the current directory. Only that directory is checked (not
subdirectories).

## What it checks

**Files.** The template is the first of `.env.example`, `.env.sample`,
`.env.template` or `.env.dist`. Every other `.env` / `.env.*` file (for
example `.env.local`, `.env.production`) is compared with it. Backups
(`*.bak`, `*~`, `*.swp`, `*.orig`) are ignored.

| Finding | Severity |
|---|---|
| key in the template but missing from an env file | problem (info in `*.local` override files) |
| key set but empty | problem |
| key defined twice | problem |
| line that can't be parsed | problem |
| key not in the template | info |
| template but no `.env` (normal in CI) | info |

**Git leaks** (when `dir` is in a git work tree):

| Finding | Severity |
|---|---|
| an env file is not git-ignored | problem; fix: add it to `.gitignore` |
| an env file is tracked by git | problem; fix: `git rm --cached <file>` |
| a staged file contains a secret | problem |
| a staged env file outside `dir` | problem |

Staged files are scanned for: AWS access key IDs and secret keys, private
keys, GitHub tokens (classic and fine-grained), Slack tokens, Google API keys
and Stripe live keys. Files over 1 MiB and binary files are skipped. Secrets
are never printed: findings show only the first 4 characters.

Values from `.env` files are never printed or included in JSON; only key
names and counts are.

**Git and the repo's own config.** tw runs git with
`-c core.fsmonitor=false`, so a repository's `.git/config` cannot make it
start a program that way. Other repo-local settings still apply, as they do
when you run git yourself: `git status` runs any `filter.*.clean` the repo
configures. Only scan folders you would run git in.

## Example

```console
$ tw env
/home/you/api · template: .env.example
  files: .env (3 keys)

✗ .env  PORT is in .env.example but missing from .env
    → add PORT=... to .env
✗ .env:2  API_KEY is empty
    → set a value for API_KEY in .env
· .env:3  DEBUG is not in .env.example

✗ 2 problem(s)
tw: 2 problem(s) found
```

With `--quiet`, only problems and warnings are printed, and a clean check
prints nothing.

With `--hook` (what the pre-commit hook runs), only leaks fail the check: a
secret in a staged file, or an env file that is tracked or staged. Everything
else, such as keys missing from `.env` or a `.env.local` that is not
git-ignored, becomes a `warning`: it is printed, but the exit code stays 0.

## tw env hook install

Adds a git pre-commit hook (at `.git/hooks/pre-commit`, or under
`core.hooksPath`) that runs `tw env --hook --quiet` on the repository top, so a
commit that would leak a `.env` file or a secret is stopped. Drift between
`.env` and `.env.example` is shown as a warning and never blocks a commit.
The hook runs `toolwright` if it is installed, otherwise `tw`; if neither is
on `PATH` (for example in a GUI git client), it skips the check instead of
blocking the commit. The hook file is created exclusively (`O_EXCL`), so a
hook that appears while you confirm is never overwritten.

It goes through the confirm flow, and it **never overwrites an existing
hook**: if one exists, the plan shows the action as blocked and you can add
`tw env --hook --quiet` to your hook yourself. To skip the hook once, use
`git commit --no-verify`.

## JSON

`data` has dir, template, `files[]` (name, role `template` | `env`, keys),
`findings[]` (kind, severity `problem` | `warning` | `info`, file, line, key,
message, fix; `warning` only with `--hook`)
and problems.

## Exit codes

| Code | When |
|---|---|
| 0 | no problems (info findings don't count) |
| 2 | `dir` doesn't exist; `hook install` outside a git repo |
| 3 | at least one problem |
| 5 | (`hook install`) aborted, or confirmation needed without a terminal |
