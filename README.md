# Toolwright (`tw`)

> Crafted tools for your terminal.

One fast, offline-first CLI that bundles everyday system, network, dev and ops
tools for Debian/Ubuntu, usable by humans and safely by AI agents.

**Status:** v0.1 in development. See [PLAN.md](PLAN.md) for the full spec.

## Build from source

```bash
make build        # -> bin/tw
make check        # build, vet, lint (Docker), unit tests
make release-snapshot && make test-deb   # .deb + install test in containers
```

## License

MIT
