#!/bin/bash
# Runs INSIDE the booted fact-check container. Prints sections:
#   ===== <label> (exit N)
# followed by the command's combined output.
# LC_ALL=C: what tw itself runs these commands with (ASCII tree glyphs, "us").
export DEBIAN_FRONTEND=noninteractive SYSTEMD_COLORS=0 SYSTEMD_PAGER= LC_ALL=C

sec() { # sec <label> <command...>
	local label=$1; shift
	local out rc
	out=$("$@" 2>&1); rc=$?
	printf '===== %s (exit %d)\n%s\n' "$label" "$rc" "$out"
}
sh_() { bash -c "$1"; }

sec os cat /etc/os-release
sec systemd-version systemctl --version
sec is-system-running systemctl is-system-running

# --- setup: user with linger, a failing unit, a hold, sshd, failed logins ---
useradd -m -s /bin/bash tester && echo 'tester:correct-horse' | chpasswd
loginctl enable-linger tester
cat > /etc/systemd/system/twfail.service <<'EOF'
[Unit]
Description=tw fact check: always fails
[Service]
ExecStart=/bin/false
EOF
systemctl daemon-reload
systemctl start twfail.service
sleep 3

# --- systemctl ---
sec list-units-json systemctl list-units --type=service --all --output=json --no-pager
sec list-units-plain systemctl list-units --type=service --all --plain --no-legend --no-pager
sec list-units-failed-json systemctl list-units --state=failed --output=json --no-pager
sec list-timers-json systemctl list-timers --all --output=json --no-pager
sec list-timers-plain systemctl list-timers --all --plain --no-legend --no-pager
sec show-cron systemctl show cron.service -p Id,LoadState,ActiveState,SubState,Result,MainPID,MemoryCurrent,NRestarts,ActiveEnterTimestamp,StateChangeTimestamp --no-pager
sec show-twfail systemctl show twfail.service -p Id,LoadState,ActiveState,SubState,Result,MainPID,MemoryCurrent,NRestarts,ActiveEnterTimestamp,StateChangeTimestamp --no-pager
sec show-missing systemctl show nosuchunit.service -p Id,LoadState,ActiveState,SubState --no-pager
sec status-missing systemctl status nosuchunit.service --no-pager
sec timer-show systemctl show apt-daily.timer -p Id,NextElapseUSecRealtime,LastTriggerUSec,Unit --no-pager
sec user-units-machine systemctl --user --machine=tester@.host list-units --type=service --all --plain --no-legend --no-pager
sec user-units-as-root systemctl --user list-units --no-pager
sec user-timers-machine-json systemctl --user --machine=tester@.host list-timers --all --output=json --no-pager

# --- systemd-analyze ---
sec analyze-time systemd-analyze time
sec analyze-blame sh_ 'systemd-analyze blame --no-pager | head -15'
sec analyze-critical-chain systemd-analyze critical-chain --no-pager
sec default-target systemctl get-default

# --- journal ---
sec journal-twfail-json journalctl -u twfail.service -n 3 -o json --no-pager
sec journal-as-user su tester -c 'journalctl -u cron -n 2 --no-pager; echo "rc=$?"'
sec journal-as-user-json su tester -c 'journalctl -n 1 -o json --no-pager; echo "rc=$?"'

# --- sshd failed logins ---
sec ssh-units systemctl list-unit-files 'ssh*' --no-pager --no-legend
systemctl start ssh.socket ssh.service 2>/dev/null
sleep 1
sshpass -p wrong ssh -o StrictHostKeyChecking=no -o PreferredAuthentications=password -o PubkeyAuthentication=no tester@127.0.0.1 true >/dev/null 2>&1
sshpass -p wrong ssh -o StrictHostKeyChecking=no -o PreferredAuthentications=password -o PubkeyAuthentication=no nosuchuser@127.0.0.1 true >/dev/null 2>&1
ssh -o BatchMode=yes -o StrictHostKeyChecking=no tester@127.0.0.1 true >/dev/null 2>&1
sleep 2
sec sshd-version sh_ 'ssh -V'
sec sshd-journal-short sh_ 'journalctl -t sshd -t sshd-session --no-pager -o short-iso'
sec sshd-journal-json sh_ 'journalctl -t sshd -t sshd-session --no-pager -o json'
sec sshd-identifiers sh_ 'journalctl -o json --no-pager | grep -o "\"SYSLOG_IDENTIFIER\":\"[^\"]*\"" | sort | uniq -c'
sec auth-log sh_ 'ls -l /var/log/auth.log; head -20 /var/log/auth.log'
sec rsyslog-priority sh_ 'apt-cache show rsyslog | grep -m1 -E "^Priority"; dpkg -s rsyslog 2>&1 | head -2'

# --- cron ---
sec crontab-l-none crontab -l
sec crontab-l-none-user su tester -c 'crontab -l'
sec etc-crontab cat /etc/crontab
sec cron-spool sh_ 'ls -ld /var/spool/cron/crontabs'
sec cron-version sh_ 'dpkg -s cron | grep -E "^Version"'
sec cron-tz-binary sh_ 'grep -c CRON_TZ /usr/sbin/cron; grep -ao "CRON_TZ[^ ]*" /usr/sbin/cron | sort -u'
sec crontab5-tz sh_ 'zcat /usr/share/man/man5/crontab.5.gz | grep -n -i -B2 -A6 "CRON_TZ\|time zone\|timezone"'
sec cron8-dst sh_ 'zcat /usr/share/man/man8/cron.8.gz | sed -n "/[Dd]aylight/,/^\.SH/p"'
sec crontab5-dow sh_ 'zcat /usr/share/man/man5/crontab.5.gz | grep -n -i -B2 -A8 "day of the month\|both fields"'
sec anacron sh_ 'dpkg -s anacron 2>&1 | head -2; ls /etc/cron.d'
echo '*/5 * * * * echo hi' | su tester -c 'crontab -'
sec crontab-l-user su tester -c 'crontab -l'

# --- apt ---
sec lists-mtime sh_ 'ls -l --time-style=full-iso /var/lib/apt/lists/ | head -8; ls -la /var/lib/apt/periodic 2>&1'
sec dist-upgrade-sim apt-get -s dist-upgrade
sec dist-upgrade-sim-user su tester -c 'apt-get -s dist-upgrade >/dev/null; echo "rc=$?"'
apt-mark hold cron >/dev/null
sec showhold apt-mark showhold
sec reboot-required sh_ 'ls -l /run/reboot-required* /var/run/reboot-required* 2>&1; ls -ld /var/run'
sec notify-reboot sh_ 'ls -l /usr/share/update-notifier/notify-reboot-required 2>&1; dpkg -S update-notifier 2>&1 | head -3'
sec phasing-config sh_ 'apt-config dump | grep -i phas; apt-get -s -o Debug::Phasing=1 dist-upgrade 2>&1 | grep -i phas | head'

# ===== v1.1 phase 2: service, cron, updates =====
# A unit that keeps restarting: fails at once, restarts after 30 s, so it is
# caught between restarts ("auto-restart").
cat > /etc/systemd/system/twloop.service <<'EOF'
[Unit]
Description=tw fact check: restarts forever
StartLimitIntervalSec=0
[Service]
ExecStart=/bin/false
Restart=always
RestartSec=30s
EOF
systemctl daemon-reload
systemctl start twloop.service
sleep 3
SHOWP=Id,Description,LoadState,ActiveState,SubState,Result,NRestarts,MainPID,MemoryCurrent,ActiveEnterTimestamp,StateChangeTimestamp

# --- service ---
sec show-multi systemctl show -p "$SHOWP" --no-pager -- cron.service twfail.service twloop.service nosuchunit.service
sec show-twloop systemctl show -p "$SHOWP" --no-pager -- twloop.service
sec list-units-loop-json sh_ 'systemctl list-units --type=service --all --output=json --no-pager | tr "}" "\n" | grep twloop'
sec show-all-services sh_ 'systemctl show -p Id,NRestarts,ActiveState,SubState,LoadState --no-pager -- $(systemctl list-units --type=service --all --plain --no-legend --no-pager | awk "{print \$1}")'
sec user-units-machine-json systemctl --user --machine=tester@.host list-units --type=service --all --output=json --no-pager
sec user-show-machine systemctl --user --machine=tester@.host show -p "$SHOWP" --no-pager -- dbus.service
sec journal-unit-json journalctl --no-pager --quiet --output=json --unit=twloop.service --lines=10
sec as-user-list-units su tester -c 'systemctl list-units --type=service --state=failed --output=json --no-pager; echo "rc=$?"'

# --- cron sources ---
sec timers-show sh_ 'systemctl show -p Id,Unit,TimersCalendar,TimersMonotonic,NextElapseUSecRealtime,LastTriggerUSec --no-pager -- $(systemctl list-units --type=timer --all --plain --no-legend --no-pager | awk "{print \$1}")'
sec cron-dirs sh_ 'ls -la /etc/cron.d /etc/cron.hourly /etc/cron.daily /etc/cron.weekly /etc/cron.monthly 2>&1'
sec cron-d-files sh_ 'for f in /etc/cron.d/*; do echo "## $f"; cat "$f"; done'
sec cron-spool-list sh_ 'ls -la /var/spool/cron/crontabs/'
sec cron-spool-tester cat /var/spool/cron/crontabs/tester
sec run-parts-names sh_ 'mkdir -p /tmp/rp && cd /tmp/rp && for n in good good.sh good-1 good_2 .hidden bad~ x.dpkg-old; do printf "#!/bin/sh\n" > "$n"; chmod +x "$n"; done; printf "#!/bin/sh\n" > noexec; run-parts --test /tmp/rp'

# --- updates ---
sec dist-upgrade-sim-root apt-get -s dist-upgrade
# Hold dpkg's lock like a running apt or unattended-upgrades would (an
# fcntl write lock, which is what apt uses; struct flock as on x86_64), then
# simulate: does -s wait, fail or ignore it? (fcntl needs the packed struct
# in a variable: the first capture passed pack() directly, perl refused,
# and the section proved nothing; it was re-checked in a plain container.)
perl -MFcntl -e 'for my $n ("/var/lib/dpkg/lock-frontend", "/var/lib/dpkg/lock") { open(my $f, ">>", $n) or die $!; my $s = pack("s s x4 q q i x4", F_WRLCK, 0, 0, 0, 0); fcntl($f, F_SETLK, $s) or die "lock $n: $!"; push @keep, $f } sleep 30' &
lockpid=$!
sleep 1
sec dist-upgrade-sim-locked sh_ 'timeout 20 apt-get -s dist-upgrade >/dev/null; echo "rc=$?"; timeout 20 apt-get install -s cron >/dev/null; echo "install-sim rc=$?"; timeout 5 apt-get install -y cron 2>&1 | tail -2; echo "real install rc=$?"'
kill $lockpid 2>/dev/null
