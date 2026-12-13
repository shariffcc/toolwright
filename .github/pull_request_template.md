## What and why

<!-- What does this change, and why? Link the issue if there is one: "Fixes #12". -->

## Checklist

- [ ] `make check` passes
- [ ] Anything that deletes, kills or changes something goes through `internal/confirm`, supports `--dry-run` and `--yes`, and has a test proving `--dry-run` changes nothing
- [ ] Docs in `docs/` are updated if a command or flag changed
