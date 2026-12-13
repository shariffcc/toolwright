# tw version

Print the version, commit, build date, Go version and platform.

```
tw version [--json]
tw --version
```

On a terminal, `tw version` also shows the logo banner. With `--json`:

```json
{
  "tool": "version",
  "version": "0.1.0",
  "ok": true,
  "data": {
    "version": "0.1.0",
    "commit": "abc1234",
    "date": "2026-12-11T00:00:00Z",
    "go_version": "go1.27.5",
    "platform": "linux/amd64"
  },
  "warnings": [],
  "error": null
}
```
