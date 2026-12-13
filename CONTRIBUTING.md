# Contributing to ToolWright

Thanks for helping. Bug reports, ideas and pull requests are all welcome.

- **Found a bug?** Open an issue with the command you ran, what you expected, and the output of `tw doctor` and `tw version`.
- **Have an idea for a command?** Open an issue first so we can agree on its scope before you write code.

## Setup

You need Go 1.27+, `git` and `make`. Linting and packaging run in Docker, so you don't need to install golangci-lint or goreleaser.

```sh
git clone https://github.com/shariffcc/toolwright.git && cd toolwright
make build    # -> bin/tw
```

## Before you open a pull request

```sh
make check    # build, vet, lint and unit tests: this is what CI runs
```

| Command | What it does |
|---|---|
| `make test` | Unit tests only |
| `make lint` | golangci-lint (Docker) |
| `make test-integration` | Runs every command, including kill and delete, in Debian 12 and Ubuntu 24.04 containers |
| `make brand` | Regenerates the logo and icons in `assets/brand/` |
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
