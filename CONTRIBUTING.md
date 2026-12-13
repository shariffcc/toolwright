# Contributing to ToolWright

Thanks for helping. Bug reports, ideas and pull requests are all welcome.

- **Found a bug?** Open an issue with the command you ran, what you expected, and the output of `tw doctor` and `tw version`.
- **Have an idea for a command?** Open an issue first so we can agree on its scope before you write code.

## How to contribute

Contributions come in as pull requests from your own fork. You don't need write access to this repo.

1. **Fork** the repo: click **Fork** at the top of [github.com/shariffcc/toolwright](https://github.com/shariffcc/toolwright).
2. **Clone your fork** and add this repo as `upstream`:

   ```sh
   git clone https://github.com/<your-username>/toolwright.git && cd toolwright
   git remote add upstream https://github.com/shariffcc/toolwright.git
   ```

3. **Create a branch** for your change:

   ```sh
   git switch -c fix/clean-missing-cache
   ```

4. **Make your change and check it:**

   ```sh
   make check    # build, vet, lint and unit tests: the same checks CI runs
   ```

5. **Commit and push to your fork:**

   ```sh
   git commit -m "fix(clean): skip missing caches"
   git push -u origin fix/clean-missing-cache
   ```

6. **Open a pull request** from your branch to `shariffcc/toolwright` `main`. GitHub shows a **Compare & pull request** button after you push. Say what changed and why, and link the issue if there is one. CI runs on every pull request.

If `main` moves on while you work, update your branch:

```sh
git fetch upstream
git rebase upstream/main
git push --force-with-lease
```

## Setup

You need Go 1.27+, `git` and `make`. Linting and packaging run in Docker, so you don't need to install golangci-lint or goreleaser. `make build` puts the binary in `bin/tw`.

| Command | What it does |
|---|---|
| `make check` | Build, vet, lint and unit tests (run this before every pull request) |
| `make test` | Unit tests only |
| `make lint` | golangci-lint (Docker) |
| `make test-integration` | Runs every command, including kill and delete, in Debian 12 and Ubuntu 24.04 containers |
| `make brand` | Regenerates the logo and icons in `assets/brand/` |
| `make site` | Builds the website into `_site/` |
| `make release-snapshot` | Builds the `.deb` and archives into `dist/` (Docker) |
| `make test-deb` | Installs the `.deb` in Debian 12 and Ubuntu 24.04 containers |

If you change command output on purpose, update the golden files with `go test ./internal/cli/ -update` and check the diff.

## How the code is laid out

- `cmd/tw`: the entry point.
- `internal/tools/<name>`: the logic of each command. It returns plain structs and doesn't print anything, so it's easy to test.
- `internal/cli`: flags, output and the JSON envelope for each command.
- `internal/confirm`: the plan → confirm → run flow for anything destructive.
- `internal/brand`: the logo. Every asset is generated from it with `make brand`.

The full design is in [PLAN.md](PLAN.md).

## Rules

- **Safety first.** Anything that deletes, kills or changes something must go through `internal/confirm`, support `--dry-run` and `--yes`, and have a test proving `--dry-run` changes nothing.
- **Never test destructive code on your real system.** Use temp dirs in unit tests and Docker containers for integration tests.
- **Keep dependencies small.** Ask in an issue before adding a new one.
- **Use conventional commit messages**, for example `feat(ports): show the container name` or `fix(clean): skip missing caches`.

By contributing, you agree that your work is licensed under the [MIT license](LICENSE).
