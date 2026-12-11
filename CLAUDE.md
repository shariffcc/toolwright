# Toolwright: rules for AI agents

## Git (hard rule)
- NEVER run `git commit`, `git push`, `git tag`, `git reset`, `git rebase`, or any
  other command that writes git history or moves refs. The maintainer commits
  everything. Read-only git (`status`, `diff`, `log`, `check-ignore`) is fine.
- At the end of each step, leave changes uncommitted and suggest a
  conventional-commit message (e.g. `feat(ports): list listening sockets`),
  with no Co-Authored-By trailer.

## Project
- Spec: `PLAN.md` (source of truth). Working agreement: `AGENT_PROMPT.md`.
- `internal/tools/*` is pure logic returning structs (no cobra/UI imports);
  `internal/cli` wires flags and output.
- Destructive actions go through `internal/confirm` with `--dry-run`/`--yes`
  and a test proving `--dry-run` changes nothing. Never run destructive
  commands against the host; use temp dirs and Docker containers.
- Per step: `go build ./...`, `go vet ./...`, `make lint`, `go test ./...`.
  Ask before Docker integration runs and `make release-snapshot`.
