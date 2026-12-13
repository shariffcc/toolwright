# tw ssl

Check TLS certificates: issuer, validity dates, days left, SANs, chain
validity and TLS version. Useful in CI to catch certificates before they
expire.

```
tw ssl [domain...] [--file domains.txt] [--warn-days N] [--timeout 10s]
```

Domains come from, in order: the arguments, else `--file` (one per line,
`#` comments allowed), else `[ssl] domains` in the config. Each can be
`host`, `host:port`, `https://host[:port]/path` or an IP (`[::1]:8443`). The
default port is 443.

| Flag | Meaning |
|---|---|
| `--file` | read domains from a file |
| `--warn-days` | fail when a certificate expires within N days (default: `[ssl] warn_days`, 14) |
| `--timeout` | connection timeout per domain (default 10s) |

Domains are checked in parallel (8 at a time) and printed in the order given.

## Statuses

| Status | Meaning |
|---|---|
| `ok` | valid, trusted, and more than `--warn-days` days left |
| `expiring` | valid but fewer than `--warn-days` days left |
| `expired` | past its expiry date |
| `invalid` | not trusted by the system roots, wrong hostname, or not yet valid |
| `error` | could not connect or complete the TLS handshake |

## Example

```console
$ tw ssl example.com old.example.com self.example.com down.example.com
DOMAIN            STATUS    DAYS  EXPIRES     ISSUER            TLS
example.com       ok        73    2027-02-22  Example CA        TLS 1.3
old.example.com   expiring  5     2027-02-22  Example CA        TLS 1.2
self.example.com  invalid   300   2027-02-22  self.example.com  TLS 1.3
down.example.com  error     -     -           -                 -
  self.example.com: x509: certificate signed by unknown authority
  down.example.com: dial tcp: connection refused
tw: 3 of 4 certificate(s) need attention
```

## JSON

`data.certificates[]` has domain, address, status, error, subject, issuer,
not_before, not_after, days_left (negative once expired), sans, chain_valid,
chain_error, tls_version and serial. `data.counts` counts rows per status, and
`data.warn_days` is the threshold used.

## Exit codes

| Code | When |
|---|---|
| 0 | every certificate is `ok` |
| 2 | no domains, a malformed domain, or a negative `--warn-days` |
| 3 | any certificate is `expiring`, `expired`, `invalid` or `error` |
