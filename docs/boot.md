# tw boot

Why startup is slow: how long each boot phase took, the units that took
longest to start, and the chain of units the default target waited for.
Read-only; it only asks `systemd-analyze`.

```
tw boot [--top 10] [--json|--plain]
```

| Flag | Meaning |
|---|---|
| `--top` | how many of the slowest units to show (default 10) |

**Phases.** Firmware, loader, kernel, initrd and userspace, as
`systemd-analyze time` reports them. A phase the machine does not have is
left out (containers and some VMs only have userspace).

**Slowest units** come from `systemd-analyze blame`. A slow unit does not
always delay the boot: units start in parallel.

**Critical chain** is `systemd-analyze critical-chain` for the default
target: the units it actually waited for, one level per indent. `@` is when
a unit became active after userspace started, `+` how long it took to start.
This is where to look first.

**Without systemd** (a container, WSL): a warning, exit 0. Right after
boot, while units are still starting, systemd has no totals yet: a warning
says to try again in a moment.

## Example

```console
$ tw boot --top 2
Boot took 16.422s
  firmware:  3.12s
  loader:    1.002s
  kernel:    2.5s
  userspace: 9.8s
  target:    graphical.target after 9.7s in userspace

TOOK   SLOWEST UNITS
6.1s   NetworkManager-wait-online.service
840ms  apt-daily.service

Critical chain (@ became active, + took to start):
graphical.target @9.7s
  multi-user.target @9.7s
    docker.service @7.2s +2.5s
```

## JSON

`data` has `available` (false without systemd), the phases in whole
milliseconds (`firmware_ms`, `loader_ms`, `kernel_ms`, `initrd_ms`,
`userspace_ms`, `total_ms`; 0 when the phase does not apply), `target` and
`target_at_ms`, `slowest[]` (unit, took_ms; slowest first) and
`critical_chain[]` (unit, depth, at_ms, took_ms; depth 0 is the target).

## Exit codes

0 on success (also without systemd), 1 if `systemd-analyze` fails, 2 for a
bad `--top`.
