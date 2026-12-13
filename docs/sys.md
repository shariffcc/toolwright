# tw sys

A one-screen snapshot of the machine: host, OS, kernel, uptime, CPU, load,
memory, swap, disks, temperature and battery.

```
tw sys [--json|--plain]
```

## What it flags

Warnings are informational. They are printed on stderr (or put in
`warnings` with `--json`), and the exit code stays 0.

| Warning | When |
|---|---|
| swap disabled | no swap configured |
| disk … is N% full | a mount is at 90% or more |
| low memory | less than 10% of RAM is available |
| high load | 1-minute load is above 2 × the number of cores |
| CPU temperature | the hottest sensor is at 85°C or more |
| battery low | below 15% and not charging |

## Example

```console
$ tw sys
box · Debian GNU/Linux 12 (bookworm)
  kernel:  6.1.0-18-amd64 (amd64)
  uptime:  3d
  cpu:     AMD Ryzen 7 5800U · 16 cores · 12% · load 0.52 0.41 0.30
  memory:  6.0 GiB / 16.0 GiB (38%)
  swap:    disabled
  temp:    48°C (k10temp_tctl)
  battery: 81% Discharging

MOUNT  FS    SIZE       USED       FREE      USE%
/      ext4  500.0 GiB  460.0 GiB  40.0 GiB  92%
! swap disabled
! disk / is 92% full
```

## JSON

`data` has `host` (hostname, os, kernel, arch, uptime_seconds, boot_time),
`cpu` (model, logical_cores, usage_percent, load_avg), `memory` and `swap`
(total_bytes, used_bytes, available_bytes, used_percent), `disks[]` (mount,
device, fs_type, total_bytes, used_bytes, free_bytes, used_percent), and
`temperature` (sensor, celsius) and `battery` (name, percent, status,
charging), which are `null` when the machine has none.

## Exit codes

0 on success, 1 if the system information can't be read.
