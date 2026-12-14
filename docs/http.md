# tw http

Check a URL: redirects, status, timings, TLS and security headers.

```
tw http <url> [--method GET|HEAD] [--timeout 10s] [--insecure] [--json|--plain]
```

| Flag | Meaning |
|---|---|
| `--method` | `GET` (default) or `HEAD` |
| `--timeout` | time limit for the whole check, redirects included (default 10s) |
| `--insecure` | do not verify the TLS certificate (never the default; a warning says so) |

Without a scheme, `https://` is assumed. Only `http://` and `https://`
are accepted.

**Redirects** are followed by hand, at most 10, and each one is listed
with its status and where it points (resolved to a full URL).

**For the final response** tw shows the status and protocol, the timings
of that request (DNS, connect, TLS, time to first byte, total; every
request uses a new connection, so they are real), the TLS version and the
certificate's days left, the server, content type and cache-control
headers, and the body **size** (the body itself is never printed; at most
10 MiB is read to measure it).

**Security headers**, each present or missing: `Strict-Transport-Security`,
`Content-Security-Policy`, `X-Frame-Options` (or CSP `frame-ancestors`),
`X-Content-Type-Options`, `Referrer-Policy`, `Permissions-Policy`. HSTS is
not expected on a plain `http://` response (browsers ignore it there).
Missing headers are one warning.

**What tw never sends:** cookies (none are kept between redirects) and
credentials. A URL with `user:password@` is requested without them, with a
warning; the same goes for a redirect location. The User-Agent is
`toolwright/<version>`. No proxy is used, so timings and TLS details are
the server's own.

## Example

```console
$ tw http http://example.com
GET http://example.com/
  301  http://example.com/  ->  https://example.com/
  302  https://example.com/  ->  https://www.example.com/
  status:        200 OK  HTTP/2.0
  final url:     https://www.example.com/
  timing:        dns 12.1 ms · connect 20.4 ms · tls 31.7 ms · first byte 88.2 ms · total 95.6 ms
  tls:           TLS 1.3, certificate 70 days left
  server:        nginx
  content type:  text/html; charset=utf-8
  cache control: max-age=600
  body:          1.2 KiB

SECURITY HEADER            STATE    VALUE
Strict-Transport-Security  present  max-age=63072000; includeSubDomains
Content-Security-Policy    missing  -
X-Frame-Options            present  DENY
X-Content-Type-Options     present  nosniff
Referrer-Policy            missing  -
Permissions-Policy         missing  -
! missing security headers: Content-Security-Policy, Referrer-Policy, Permissions-Policy
```

## JSON

`data` has url, method, final_url, status (0 when no response arrived),
proto, `redirects[]` (url, status, location), `timing` (dns_ms,
connect_ms, tls_ms, ttfb_ms, total_ms; a phase that did not happen is 0),
`tls` (version, subject, issuer, not_after, days_left, verified; null for
http://), `headers` (server, content_type, cache_control,
content_length), `security[]` (name, present, value, applies),
body_bytes, body_truncated, and error (why the request failed).

## Exit codes

0 when the final status is below 400. 3 (`check_failed`) when it is 400 or
more, or the request failed (refused, timeout, bad certificate, more than
10 redirects). 1 with `network_unavailable` when there is no network path
at all: no route to the host, a DNS lookup that times out, or a DNS
failure (such as the systemd-resolved stub's SERVFAIL) while the routing
table (`/proc/net/route`, `/proc/net/ipv6_route`) has no default route.
With a default route, a SERVFAIL means the domain's DNS is broken: exit 3.
2 for a bad URL, method or flag. Error messages never repeat the URL, so
credentials in it are never printed; an unparsable redirect location is
shown as `(invalid location)`.

With exit 3 the result is still in `data`.

## MCP

The `http` tool takes `url`, `method` (`GET` or `HEAD`) and
`timeout_seconds` (at most 60). There is no `insecure` over MCP: an agent
cannot switch certificate checks off. Over MCP, tw refuses to connect to
loopback, link-local (including the cloud metadata address
169.254.169.254), private (RFC 1918, IPv6 ULA) and unspecified addresses,
redirects included, unless `[mcp] allow_private_targets = true`. The check
is made on the resolved address right before connecting, so a public name
that resolves to 127.0.0.1 is refused too. A refused target is a `usage`
error. The CLI has no such limit. It uses the network, so
`tw mcp --offline` hides it. As for every tool, URLs in the result lose
their query string and fragment.
