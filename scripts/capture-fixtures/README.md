# Fact checks behind testdata/fixtures

Used once for v1.1 phase 1 (2026-12-13) to check how systemd, journald,
sshd, cron, apt and docker really behave on the supported releases, and to
capture real output for parser tests. Never run by CI. Keep the output
directory outside the repo.

- `run.sh <image> <dir>`: starts one `--rm --privileged` container (systemd
  as PID 1, no bind mounts), installs systemd, cron, openssh-server and
  sshpass, then pipes `inside.sh` into it over stdin. Output goes to
  `<dir>/out-<image>.txt`, one `===== <label> (exit N)` section per command.
  Run as: `for i in debian:12 ubuntu:22.04 ubuntu:24.04; do bash run.sh $i /tmp/twfacts & done; wait`
- `inside.sh`: the commands, run inside the booted container.
- `extra.sh <dir>`: checks that need no systemd (apt's update marker, phased
  updates, docker stats), in plain `--rm` containers. These were first run
  as one-off commands; `extra.sh` is a cleaned-up copy of them, not the
  literal commands, and was not re-run as a whole.
- `split.py <dir> <fixtures dir>`: turns `out-*.txt` and the two stats files
  into `testdata/fixtures/<topic>/<image>/<label>` with a 3-line `#` header
  (image and versions, command, exit status), and scrubs host details (boot
  ID; docker memory/pids limits and CPU count).

`inside.sh` runs everything with `LC_ALL=C`, as tw does. The systemd, ssh,
cron and apt fixtures were recaptured that way on 2026-12-13 (the first
capture used `C.UTF-8`, which draws `└─` and prints `µs`).
- `bench.sh <binary> <runs> <args...>`: median wall time over `<runs>` runs
  (after 3 warm-ups), summed package-init time (`GODEBUG=inittrace=1`) and
  binary size. Used for the go-sdk before/after numbers:
  `bash bench.sh bin/tw 20 sys`.
