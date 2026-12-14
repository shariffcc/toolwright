# tw net

This machine's network at a glance: interfaces, gateways, DNS servers,
public IP and latency.

```
tw net [--local] [--all] [--json|--plain]
```

| Flag | Meaning |
|---|---|
| `--local` | skip the public IP and latency checks: nothing leaves the machine |
| `--all` | also list loopback and `veth*` interfaces (container links; there can be dozens on a Docker host) |

**Local parts** (always shown, read from this machine only):

- **interfaces**: name, state (the kernel's operstate: `up`, `down`,
  `dormant`, `unknown`…), MAC, MTU and IPv4/IPv6 addresses;
- **default gateways** from `/proc/net/route` and `/proc/net/ipv6_route`;
- **DNS servers** from `/etc/resolv.conf` (and its search domains). When
  they are systemd-resolved's local stub (`127.0.0.53`), tw also asks
  `resolvectl dns` for the real upstream servers, per interface.

**Remote parts** (skipped with `--local`), in parallel with a 3 s timeout
each:

- **public IPv4 and IPv6**, from `[net] public_ip_url` and
  `public_ip6_url` (default ipify). Each lookup is forced over its IP
  family, so a machine without IPv6 fails the IPv6 lookup quickly. Set a
  URL to `""` to turn that lookup off.
- **latency**: the TCP connect time to each of `[net] latency_targets`
  (default `1.1.1.1:443`, `8.8.8.8:443`). No ICMP, so no root needed.

No proxy is used for these checks. A remote check that fails is a
warning (on many networks the IPv6 lookup always fails). When **every**
remote check fails, the network is unreachable: tw still prints the local
parts and exits 1 with `network_unavailable`.

## Example

```console
$ tw net
INTERFACE  STATE  MAC                IPV4             IPV6
eth0       up     52:54:00:12:34:56  192.168.1.20/24  fe80::5054:ff:fe12:3456/64
wlan0      down   aa:bb:cc:dd:ee:ff  -                -

  gateway:     192.168.1.1 (eth0), fe80::1 (eth0)
  dns:         127.0.0.53 (systemd-resolved stub)
  upstream:    192.168.1.1 (eth0)
  search:      lan
  public ipv4: 203.0.113.7
  public ipv6: failed
  latency:     1.1.1.1:443 12.3 ms, 8.8.8.8:443 failed
! public ipv6: network unreachable
! latency to 8.8.8.8:443: timeout
```

## JSON

`data` has:

- `interfaces[]`: name, state, mac, mtu, ipv4[], ipv6[] (CIDR), loopback;
- `gateways[]`: family (`ipv4`/`ipv6`), address, interface, metric;
- `dns`: servers[], search[], stub (true behind systemd-resolved),
  upstream[] (scope `global` or an interface name, servers[]);
- `local`: true when the remote checks were skipped;
- `public[]`: family, address, source (the URL asked), error;
- `latency[]`: target, ms (null when it failed), error;
- `remote_ok`, `remote_failed`: how many remote checks worked or failed.

## Exit codes

0 normally, also when some remote checks failed (warnings). 1 with
`network_unavailable` when every remote check failed (the local parts are
still in `data`). 2 for a bad flag.

## MCP

The `net` tool takes `local` and `all`. With `tw mcp --offline` it is
still offered, but always runs in local mode, whatever the input says.
