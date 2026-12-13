# tw updates

Which package updates are waiting, which of them fix security problems, and
whether the machine needs a reboot. Offline and without root.

```
tw updates [--json|--plain]
```

**Offline.** tw never runs `apt update`: it reads what apt already knows.
It shows how long ago apt last updated its package lists, and warns with
`sudo apt update` when that was more than a day ago (or never), because
the answer is only as fresh as the lists. "Last updated" is the date of
`/var/lib/apt/periodic/update-success-stamp`, written only after an
update that worked; without it, of `/var/lib/apt/lists/partial`, touched
by every `apt update` (even one that failed). The list files' own dates are
the servers' and say nothing about when apt ran.

**Pending updates** come from apt's simulation, `apt-get -s dist-upgrade`:
no root, no lock, nothing changes. Each update lists the suites it comes
from; it is a **security** update when any of them ends in `-security`
(`noble-security`, `jammy-security`, and Debian 12's `oldstable-security`).
Security updates come first. A package an upgrade newly installs (a new
kernel, say) shows as `(new)`.

**Also shown**

- held packages (`apt-mark showhold`), which upgrades skip;
- on Ubuntu, updates deferred by phasing (rolled out to a share of machines
  at a time), when apt reports them;
- packages the upgrade would remove;
- whether a reboot is required (`/run/reboot-required`, with the packages
  that asked for it). Debian rarely writes that file, so tw also warns when
  a newer kernel of the same flavour (`amd64`, `generic`, `cloud-amd64`…)
  than the running one is installed in `/boot`.

## Example

```console
$ tw updates
3 update(s) pending, 1 security
  lists updated: 3h ago
  held:          docker-ce
  reboot:        required (linux-base)
PACKAGE                       INSTALLED             NEW                             FROM
tar                           1.35+dfsg-3ubuntu0.4  1.35+dfsg-3ubuntu0.5  security  noble-security
curl                          8.5.0-2ubuntu10.5     8.5.0-2ubuntu10.6               noble-updates
linux-image-6.8.0-50-generic  (new)                 6.8.0-50.51                     noble-updates
tw: 1 security update(s) pending, a reboot is required
```

## JSON

`data` has `available` (false without apt), `lists_updated` (absent if
never), `lists_stale`, `upgrades[]` (name, current (absent for a new
package), version, arch, origins (e.g. `Ubuntu:24.04/noble-security`),
security), `security` (how many), `phased[]`, `removals[]`, `held[]`,
`reboot_required`, `reboot_packages[]`, `running_kernel` and
`newest_kernel` (only when a newer kernel is installed).

## Exit codes

3 when security updates are pending or a reboot is required. 0 otherwise,
also without apt (with a warning). 1 if apt's simulation fails (for
example after an interrupted `dpkg`). 2 for a bad flag.

With exit 3 the report is still in `data`; the envelope has `ok: false`
and `error.code` `check_failed`, and over MCP the result is an error.
