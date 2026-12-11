You are building **Toolwright** (`tw`), an offline-first, all-in-one CLI for Debian/Ubuntu written in Go. The full spec is in `PLAN.md`. Read it completely before writing any code, and treat it as the source of truth.

## Your task now: build v0.1 (MVP) only

Scope (from PLAN.md §9): `sys`, `ports` (+kill), `disk`, `clean`, `repos`, `env`, `ssl`, `version`, `doctor`, `completion`, `config`, plus the shared foundations (output renderer, JSON envelope, exit codes, confirm flow, config). Do **not** start v0.2+ features.

## How to work

1. **Plan first.** Before coding, reply with:
   - the order you will build things in (foundations first: root command, output, confirm, config; then commands one by one)
   - any part of PLAN.md you think is wrong, risky or unclear, with your suggested change
   Then wait for my approval.
2. **Build in small, reviewable steps.** One command (or one foundation piece) per step. After each step: run `go build ./...`, `go vet ./...`, `golangci-lint run`, and the tests. **Never run `git commit`, `push`, `tag`, `reset`, `rebase` or any other command that writes git history: the maintainer commits everything.** Leave changes uncommitted and end the step with a suggested conventional-commit message (`feat(ports): ...`), without a Co-Authored-By trailer.
3. **Keep the architecture rule:** `internal/tools/*` holds pure logic that returns structs, with no cobra or UI imports. `internal/cli` wires the flags and output. The MCP server will reuse these tools later, so don't put logic in the CLI layer.
4. **Safety is non-negotiable.** Any command that deletes, kills or modifies something must go through `internal/confirm`, support `--dry-run` and `--yes`, and have a test proving `--dry-run` changes nothing. Never run destructive commands against my real system while developing. Use temp dirs and Docker containers.
5. **Testing:** abstract filesystem and exec access behind small interfaces so the logic is unit-testable. Use golden files for table and JSON output. Add Docker-based integration tests for Debian 12 and Ubuntu 24.04.
6. **Packaging:** set up `goreleaser` + `nfpm` so `make release-snapshot` produces a working `.deb` that installs `/usr/bin/tw`, a `/usr/bin/toolwright` symlink, shell completions and man pages. Verify it by installing it in a fresh `debian:12` container.
7. **Dependencies:** stick to the stack in PLAN.md §2. Ask before adding anything else.

## I am learning Go

Write idiomatic, readable Go, not clever Go. When you use a pattern that may be new to a Go beginner (interfaces for testability, context cancellation, error wrapping with `%w`, goroutines/errgroup, functional options), add a short comment explaining *why*. At the end of each step, give me 2–3 lines on the Go concepts that step used.

## Definition of done for v0.1

Every checkbox in PLAN.md §9 "v0.1" is ticked, CI is green, and `README.md` shows install instructions plus an example of each command's output.

Start by reading PLAN.md and replying with your build plan and questions.
