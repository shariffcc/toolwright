# Real command output, captured for parser tests

Every file here is the unedited output of a real command, captured in a fresh
`--rm` container (no host bind mounts) by the scripts in `scripts/capture-fixtures/` so parsers are tested against what the
tools really print, not hand-written samples.

Commands ran with `LC_ALL=C`, as tw runs them: ASCII tree branches
(`` `- ``, `|-`), `us` for microseconds. Host details that leak into a
container's output are scrubbed by `split.py`: the journal's `_BOOT_ID` and
the `b=` part of `__CURSOR` (the host's boot ID) are zeros; in docker stats
the memory and pids limits and `online_cpus` are fixed values, and
`system_cpu_usage` is scaled with `online_cpus` so CPU% is unchanged.

Each file starts with three `#` header lines (image and versions, the exact
command, its exit status). `testutil.Fixture` strips exactly those three before a test
sees the data, so the output's own `#` lines (crontab comments) stay.

- `systemd/`, `ssh/`, `cron/`, `apt/`: `debian:12`, `ubuntu:22.04`,
  `ubuntu:24.04`, each booted with systemd as PID 1 (`--privileged`, the only
  place that flag was used) with `systemd systemd-sysv dbus dbus-user-session
  cron openssh-server openssh-client sshpass procps` installed.
  A user `tester` (linger on), a unit `twfail.service` that always fails, and
  a few failed ssh logins (wrong password, unknown user) were set up first.
  A second capture for v1.1 Phase 2 (same images and setup, plus a unit
  `twloop.service` with `Restart=always`, and a crontab for `tester`) added
  the multi-unit `systemctl show` files (`show-multi`, `show-all-services`,
  `timers-show`), `--machine=tester@.host` user-manager output,
  `journal-unit-json`, and `cron/*/cron-d-files.txt` and
  `cron-spool-tester.txt` (`split.py --phase2` writes only those).
- `docker/`: the host's dockerd (29.1.3, API 1.52) and a `debian:12`
  container running a busy loop (the stats files). `system-df.json` is
  from a throwaway `docker:dind` daemon (29.10.2, API 1.57; `--rm`, no
  host mounts, `--privileged` because dind needs it) with a few busybox
  containers, images and volumes of its own, never the host's daemon.

The commands are in `scripts/capture-fixtures/inside.sh` and `extra.sh`.
