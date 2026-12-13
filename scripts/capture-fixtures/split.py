#!/usr/bin/env python3
"""Split fact-check output into testdata/fixtures files.

Usage: split.py [--phase2] <capture dir> <fixtures dir>

--phase2 writes only the labels added for v1.1 phase 2 (see PHASE2).

<capture dir> holds run.sh's out-<image>.txt files and extra.sh's
stats-one-shot.json / stats-stream-false.json. Each fixture gets a 3-line
'#' header (image and versions, command, exit status) that
testutil.Fixture strips. The capture date in the headers is fixed to the
day the fixtures were taken; change CAPTURED when re-capturing.

Host details that leak into the containers' output are scrubbed: the boot
ID (journal _BOOT_ID and the b= part of __CURSOR come from the host
kernel), and in docker stats the memory and pids limits and online_cpus.
system_cpu_usage is scaled with online_cpus, so the CPU percentage
computed from the fixture is unchanged.
"""
import os
import re
import sys

CAPTURED = "2026-12-13"
IMAGES = ["debian-12", "ubuntu-22.04", "ubuntu-24.04"]

# label -> (topic folder, command as shown in the header)
CMDS = {
    "list-units-json": ("systemd", "systemctl list-units --type=service --all --output=json --no-pager"),
    "list-units-plain": ("systemd", "systemctl list-units --type=service --all --plain --no-legend --no-pager"),
    "list-units-failed-json": ("systemd", "systemctl list-units --state=failed --output=json --no-pager"),
    "list-timers-json": ("systemd", "systemctl list-timers --all --output=json --no-pager"),
    "list-timers-plain": ("systemd", "systemctl list-timers --all --plain --no-legend --no-pager"),
    "show-cron": ("systemd", "systemctl show cron.service -p Id,LoadState,ActiveState,SubState,Result,MainPID,MemoryCurrent,NRestarts,ActiveEnterTimestamp,StateChangeTimestamp --no-pager"),
    "show-twfail": ("systemd", "systemctl show twfail.service -p Id,LoadState,ActiveState,SubState,Result,MainPID,MemoryCurrent,NRestarts,ActiveEnterTimestamp,StateChangeTimestamp --no-pager  (twfail.service runs /bin/false)"),
    "show-missing": ("systemd", "systemctl show nosuchunit.service -p Id,LoadState,ActiveState,SubState --no-pager"),
    "status-missing": ("systemd", "systemctl status nosuchunit.service --no-pager  (stderr)"),
    "user-units-machine": ("systemd", "systemctl --user --machine=tester@.host list-units --type=service --all --plain --no-legend --no-pager  (as root, tester has linger)"),
    "user-units-as-root": ("systemd", "systemctl --user list-units --no-pager  (as root, no session bus; stderr)"),
    "analyze-time": ("systemd", "systemd-analyze time  (container: no firmware/loader/kernel phases)"),
    "analyze-blame": ("systemd", "systemd-analyze blame --no-pager | head -15"),
    "analyze-critical-chain": ("systemd", "systemd-analyze critical-chain --no-pager"),
    "journal-twfail-json": ("systemd", "journalctl -u twfail.service -n 3 -o json --no-pager"),
    "journal-as-user": ("systemd", "journalctl -u cron -n 2 --no-pager  (as an unprivileged user, not in adm/systemd-journal; stdout+stderr, then rc)"),
    "sshd-journal-short": ("ssh", "journalctl -t sshd -t sshd-session --no-pager -o short-iso  (after one wrong password, one invalid user, one publickey-only attempt)"),
    "sshd-journal-json": ("ssh", "journalctl -t sshd -t sshd-session --no-pager -o json  (same events)"),
    "crontab-l-none": ("cron", "crontab -l  (root has no crontab; stderr)"),
    "etc-crontab": ("cron", "cat /etc/crontab"),
    "crontab-l-user": ("cron", 'crontab -l  (user crontab "*/5 * * * * echo hi")'),
    "dist-upgrade-sim": ("apt", "apt-get -s dist-upgrade  (right after apt-get update)"),
    "showhold": ("apt", "apt-mark showhold  (after apt-mark hold cron)"),
    # v1.1 phase 2 (second capture, same day)
    "show-multi": ("systemd", "systemctl show -p Id,Description,LoadState,ActiveState,SubState,Result,NRestarts,MainPID,MemoryCurrent,ActiveEnterTimestamp,StateChangeTimestamp --no-pager -- cron.service twfail.service twloop.service nosuchunit.service  (twloop.service: ExecStart=/bin/false, Restart=always, RestartSec=30s)"),
    "show-all-services": ("systemd", "systemctl show -p Id,NRestarts,ActiveState,SubState,LoadState --no-pager -- <every service from list-units --all>"),
    "user-units-machine-json": ("systemd", "systemctl --user --machine=tester@.host list-units --type=service --all --output=json --no-pager  (as root, tester has linger)"),
    "user-show-machine": ("systemd", "systemctl --user --machine=tester@.host show -p Id,Description,LoadState,ActiveState,SubState,Result,NRestarts,MainPID,MemoryCurrent,ActiveEnterTimestamp,StateChangeTimestamp --no-pager -- dbus.service"),
    "journal-unit-json": ("systemd", "journalctl --no-pager --quiet --output=json --unit=twloop.service --lines=10"),
    "timers-show": ("systemd", "systemctl show -p Id,Unit,TimersCalendar,TimersMonotonic,NextElapseUSecRealtime,LastTriggerUSec --no-pager -- <every timer from list-units --type=timer --all>"),
    "cron-d-files": ("cron", 'for f in /etc/cron.d/*; do echo "## $f"; cat "$f"; done'),
    "cron-spool-tester": ("cron", "cat /var/spool/cron/crontabs/tester  (as root; installed with crontab -)"),
}

# Labels of the second capture: split.py --phase2 writes only these, so the
# fixtures of the first capture stay as they were.
PHASE2 = ["show-multi", "show-all-services", "user-units-machine-json", "user-show-machine",
          "journal-unit-json", "timers-show", "cron-d-files", "cron-spool-tester"]

# extra.sh output file -> (fixture name, query string shown in the header)
STATS = [
    ("stats-one-shot.json", "stats-one-shot", "stream=false&one-shot=true"),
    ("stats-stream-false.json", "stats-stream-false", "stream=false"),
]
DOCKER_HOST = "host dockerd 29.1.3 (API 1.52), container debian:12 running a busy loop"

FAKE_BOOT_ID = "0" * 32
FAKE_CPUS = 4
FAKE_MEM_LIMIT = 8 << 30
FAKE_PIDS_LIMIT = 4096

SECTION = re.compile(r"^===== (\S+) \(exit (\d+)\)\n(.*?)(?=^===== |\Z)", re.S | re.M)


def scrub_journal(text):
    text = re.sub(r'("_BOOT_ID"\s*:\s*")[0-9a-f]{32}"', r'\g<1>' + FAKE_BOOT_ID + '"', text)
    return re.sub(r"(;b=)[0-9a-f]{32}(;)", r"\g<1>" + FAKE_BOOT_ID + r"\g<2>", text)


def scrub_stats(text):
    m = re.search(r'"online_cpus":(\d+)', text)
    real_cpus = int(m.group(1)) if m and int(m.group(1)) > 0 else FAKE_CPUS

    def scale(m):
        return f'{m.group(1)}{int(m.group(2)) * FAKE_CPUS // real_cpus}'
    # Only scale when the real count is known (one-shot leaves precpu at 0).
    text = re.sub(r'("system_cpu_usage":)(\d+)', scale, text)
    text = re.sub(r'("online_cpus":)[1-9]\d*', rf"\g<1>{FAKE_CPUS}", text)
    text = re.sub(r'("memory_stats":\{.*?"limit":)\d+', rf"\g<1>{FAKE_MEM_LIMIT}", text, flags=re.S)
    return re.sub(r'("pids_stats":\{[^}]*"limit":)\d+', rf"\g<1>{FAKE_PIDS_LIMIT}", text)


def write(path, header, body):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w") as f:
        f.write(header + body)


def main(src, dst, only=None):
    for img in IMAGES:
        with open(os.path.join(src, f"out-{img}.txt")) as f:
            txt = f.read()
        secs = {m.group(1): (int(m.group(2)), m.group(3)) for m in SECTION.finditer(txt)}
        osr = dict(re.findall(r'^(\w+)="?([^"\n]*)"?$', secs["os"][1], re.M))
        sysv = secs["systemd-version"][1].splitlines()[0]
        image = img.replace("-", ":", 1)
        for label, (topic, cmd) in CMDS.items():
            if only is not None and label not in only:
                continue
            rc, out = secs[label]
            ext = ".json" if label.endswith("json") else ".txt"
            header = (f"# image: {image} ({osr['PRETTY_NAME']}; {sysv}), captured {CAPTURED}\n"
                      f"# command: {cmd}\n# exit: {rc}\n")
            write(os.path.join(dst, topic, img, label + ext), header, scrub_journal(out))

    if only is not None:
        return
    for src_name, name, query in STATS:
        with open(os.path.join(src, src_name)) as f:
            body = f.read()
        body = scrub_stats(body)
        header = (f"# image: {DOCKER_HOST}, captured {CAPTURED}; host limits and CPU count scrubbed\n"
                  f"# command: GET /containers/<id>/stats?{query}\n# exit: 0\n")
        write(os.path.join(dst, "docker", name + ".json"), header, body)


if __name__ == "__main__":
    args = sys.argv[1:]
    only = None
    if args and args[0] == "--phase2":
        only, args = PHASE2, args[1:]
    if len(args) != 2:
        sys.exit(__doc__)
    main(args[0], args[1], only)
