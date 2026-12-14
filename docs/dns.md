# tw dns

Ask several DNS resolvers the same questions and see whether they agree.

```
tw dns <domain> [--type A,MX,...] [--resolver IP[:port]]... [--strict] [--timeout 2s] [--json|--plain]
```

| Flag | Meaning |
|---|---|
| `-t, --type` | record types to compare: `A`, `AAAA`, `CNAME`, `MX`, `TXT`, `NS` (default all; comma-separated or repeated) |
| `--resolver` | ask only these resolvers (repeatable), instead of the configured ones and the system resolver |
| `--strict` | fail when A/AAAA addresses differ too |
| `--timeout` | timeout per query (default 2s) |

**Resolvers.** `[dns] resolvers` from the config, or, when that is empty,
8 public ones: Cloudflare `1.1.1.1`, Google `8.8.8.8`, Quad9 `9.9.9.10`,
OpenDNS `208.67.222.222`, AdGuard `94.140.14.140`, Control D `76.76.2.0`,
UltraDNS `64.6.64.6` and DNS.SB `185.222.222.222`. Where a provider has a
filtering and an unfiltered service, the unfiltered one is used, so a
blocklist does not look like a disagreement. The **system resolver** (each
`nameserver` in `/etc/resolv.conf`; behind systemd-resolved that is
`127.0.0.53`) is always added and shown as `system <ip>`.

**How it asks.** tw speaks DNS itself: the name is always sent as an FQDN
with a trailing dot (no search domains), `/etc/hosts` is never read, each
query goes over UDP (EDNS0, 1232 bytes) and is asked again over TCP when
the answer is truncated. All queries run in parallel.

**How it compares.** For each type, the answers of the resolvers that
answered (NOERROR or NXDOMAIN) are sorted and grouped; the table shows
each group with its TTL range and resolvers ("all N" when everyone
agrees). TTLs are never compared: cached TTLs always differ. NXDOMAIN and
an empty NOERROR both mean "no record". A resolver that returns SERVFAIL
or REFUSED, times out or cannot be reached has failed: a warning, and it
is left out of the comparison.

## Example

```console
$ tw dns example.com --type a,mx,aaaa
example.com.  (3 resolvers)
TYPE  STATUS    ANSWER                  TTL      RESOLVERS
A     agree     192.0.2.1               120-300  all 3
MX    CONFLICT  10 mx1.example.com.     3600     cloudflare
                20 mx2.example.com.
                10 old-mx.example.com.  60       google
AAAA  agree     (no record)             -        all 3
! resolver system 127.0.0.53 (127.0.0.53:53): timeout (MX)
tw: resolvers disagree on MX for example.com.
```

`differ` in the status column means A/AAAA addresses differ, which is
normal for CDNs and geo-DNS (a warning; `--strict` makes it a CONFLICT).

Domain labels may hold letters, digits, `-` (not first or last) and `_`;
a type given twice (`--type a,A`) is asked once.

## JSON

`data` has `domain` (with the trailing dot), `resolvers[]` (name,
address, system), `strict`, `conflicts` (how many types conflict),
`reachable` (false when no resolver answered anything) and `results[]`,
one per type:

- `type`, `answered`, `failed`, `agree`, `conflict`;
- `answers[]`, one per resolver: resolver, status (`NOERROR`,
  `NXDOMAIN`, `SERVFAIL`, `REFUSED`, `timeout`, `error`), values[]
  (sorted; names lower-cased with the trailing dot; MX as `10 host.`; TXT
  strings joined), ttl (the lowest; null without records), tcp (true when
  the answer came over TCP after truncation), error, ms;
- `groups[]`, largest first: values[], resolvers[], ttl_min, ttl_max.

## Exit codes

0 when the resolvers that answered agree. 3 (`check_failed`) when they
disagree on whether a record exists, or on NS, MX, TXT or CNAME values;
on A/AAAA values only with `--strict`. 1 with `network_unavailable` when
no resolver answered at all. 2 for a bad domain, type, resolver or flag.

With exit 3 the report is still in `data`.

## MCP

The `dns` tool takes `domain`, `types`, `resolvers` and `strict`. It uses
the network, so `tw mcp --offline` hides it. Addresses given in
`resolvers` must not be loopback, link-local, private or unspecified
(a `usage` error) unless `[mcp] allow_private_targets = true`; the
configured and system resolvers are the user's own choice and are not
restricted.
