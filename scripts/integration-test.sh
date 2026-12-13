#!/usr/bin/env bash
# Run every command (v1.0, and v1.1 as it is built) inside a throwaway container, including the real
# kill/delete paths that must never run on a developer's machine.
#
#   scripts/integration-test.sh debian:12 [path/to/static/tw]
#
# The binary (default bin/tw, built by `make build` with CGO_ENABLED=0) is
# mounted read-only. The container is removed afterwards (--rm). It installs
# git and netcat from the distro archive, so it needs network access.
set -euo pipefail

image="${1:?usage: $0 <image> [binary]}"
bin="$(realpath "${2:-bin/tw}")"
[[ -x "$bin" ]] || { echo "no executable at $bin (run: make build)" >&2; exit 1; }

echo "==> $image: integration tests"
docker run --rm -v "$bin:/usr/local/bin/tw:ro" "$image" bash -euo pipefail -c '
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq >/dev/null
  apt-get install -y -qq --no-install-recommends git netcat-openbsd ca-certificates >/dev/null

  fails=0
  # check NAME EXPECTED_EXIT CMD...: runs CMD, compares the exit code.
  check() {
    local name=$1 want=$2; shift 2
    printf "  %-60s" "$name"
    set +e; out=$("$@" 2>&1); got=$?; set -e
    if [[ $got == "$want" ]]; then echo ok; else echo "FAIL (exit $got, want $want)"; echo "$out" | sed "s/^/      /"; fails=$((fails+1)); fi
  }
  # has NAME CMD...: CMD must succeed (used for assertions on state).
  has() { check "$1" 0 "${@:2}"; }

  export GIT_CONFIG_GLOBAL=/tmp/gitconfig
  git config --global user.name t; git config --global user.email t@example.com
  git config --global init.defaultBranch main

  echo "-- meta"
  check "tw version"                                     0 tw version
  check "unknown command exits 2"                        2 tw nope
  has   "tw version --json is ok:true"                   sh -c "tw version --json | grep -q \"\\\"ok\\\": true\""
  check "tw doctor"                                      0 tw doctor
  check "tw config init --dry-run"                       0 tw config init --dry-run
  has   "config not written by dry run"                  test ! -e /root/.config/toolwright/config.toml

  echo "-- sys"
  check "tw sys"                                         0 tw sys
  has   "tw sys --json has disks"                        sh -c "tw sys --json | grep -q \"\\\"disks\\\"\""

  echo "-- ports"
  nc -lk 127.0.0.1 4567 >/dev/null 2>&1 & ncpid=$!
  sleep 0.5
  has   "tw ports 4567 shows nc"                         sh -c "tw ports 4567 --json | grep -q \"\\\"process\\\": \\\"nc\""
  check "tw ports kill --dry-run"                        0 tw ports kill 4567 --dry-run
  has   "nc still running after dry run"                 kill -0 $ncpid
  check "tw ports kill without tty/--yes refuses"        5 tw ports kill 4567
  has   "nc still running after refusal"                 kill -0 $ncpid
  check "tw ports kill --yes"                            0 tw ports kill 4567 --yes
  wait $ncpid 2>/dev/null || true
  has   "nc is gone"                                     sh -c "! kill -0 $ncpid 2>/dev/null"
  check "tw ports kill on a free port fails"             1 tw ports kill 4567 --yes

  echo "-- disk"
  mkdir -p /root/proj/web/node_modules/react && head -c 200000 /dev/zero > /root/proj/web/node_modules/react/index.js
  check "tw disk /root/proj"                             0 tw disk /root/proj
  has   "node_modules reported"                          sh -c "tw disk /root/proj --json | grep -q \"\\\"kind\\\": \\\"node_modules\\\"\""
  has   "disk never deletes without a tty"               test -d /root/proj/web/node_modules

  echo "-- clean"
  mkdir -p /var/cache/apt/archives/partial && head -c 1000000 /dev/zero > /var/cache/apt/archives/fake_1.0_all.deb
  mkdir -p /root/.cache/pip/http && head -c 50000 /dev/zero > /root/.cache/pip/http/blob
  check "tw clean --dry-run"                             0 tw clean --dry-run
  has   "apt cache kept by dry run"                      test -e /var/cache/apt/archives/fake_1.0_all.deb
  has   "pip cache kept by dry run"                      test -d /root/.cache/pip
  check "tw clean without tty/--yes refuses"             5 tw clean --only apt,caches
  check "tw clean --only bogus"                          2 tw clean --only bogus
  check "tw clean --only apt,caches --yes"               0 tw clean --only apt,caches --yes
  has   "apt cache cleaned"                              test ! -e /var/cache/apt/archives/fake_1.0_all.deb
  has   "pip cache deleted"                              test ! -e /root/.cache/pip
  has   "audit log written"                              sh -c "grep -q clean.apt-cache /root/.local/state/toolwright/audit.jsonl"

  echo "-- clean as a normal user"
  useradd -m tester
  head -c 1000000 /dev/zero > /var/cache/apt/archives/fake_1.0_all.deb  # something for apt to clean
  check "system items blocked without sudo"              0 su tester -c "tw clean --only apt --dry-run"
  has   "plan says needs sudo"                           sh -c "su tester -c \"tw clean --only apt --dry-run --json\" | grep -q \"needs sudo\""

  echo "-- repos"
  mkdir -p /root/projects
  git init -q /root/projects/clean && git -C /root/projects/clean commit -q --allow-empty -m init
  git init -q /root/projects/dirty && git -C /root/projects/dirty commit -q --allow-empty -m init
  touch /root/projects/dirty/new.txt
  check "tw repos"                                       0 tw repos
  has   "two repos found"                                sh -c "tw repos --json | grep -q \"\\\"total\\\": 2\""
  has   "--dirty lists the dirty repo"                   sh -c "tw repos --dirty --json | grep -q \"\\\"name\\\": \\\"dirty\\\"\""
  check "tw repos pull --dry-run"                        0 tw repos pull --dry-run

  echo "-- env"
  mkdir -p /root/app && cd /root/app && git init -q
  printf "A=\nB=\n" > .env.example; printf "A=1\n" > .env
  check "missing key exits 3"                            3 tw env
  printf ".env\n" > .gitignore; printf "A=1\nB=2\n" > .env
  check "complete and ignored .env exits 0"              0 tw env
  check "tw env hook install --dry-run"                  0 tw env hook install --dry-run
  has   "no hook after dry run"                          test ! -e .git/hooks/pre-commit
  check "tw env hook install --yes"                      0 tw env hook install --yes
  has   "hook is executable"                             test -x .git/hooks/pre-commit
  has   "second install is blocked"                      sh -c "tw env hook install --yes --json | grep -q already"
  cd /

  echo "-- ssl"
  check "unreachable host exits 3"                       3 tw ssl 127.0.0.1:1 --timeout 2s
  check "no domains is a usage error"                    2 tw ssl

  echo "-- proc"
  sleep 300 & sleeppid=$!
  check "tw proc"                                        0 tw proc
  has   "tw proc sleep finds the sleeper"                sh -c "tw proc sleep --json | grep -q \"\\\"pid\\\": $sleeppid\""
  check "bad --sort is a usage error"                    2 tw proc --sort name
  kill $sleeppid

  echo "-- boot (no systemd in this container)"
  check "tw boot without systemd exits 0"                0 tw boot
  has   "tw boot --json says unavailable"                sh -c "tw boot --json | grep -q \"\\\"available\\\": false\""

  echo "-- service (no systemd in this container)"
  check "tw service without systemd exits 0"             0 tw service
  check "tw service <name> without systemd exits 0"      0 tw service cron.service
  has   "tw service --json says unavailable"             sh -c "tw service --json | grep -q \"\\\"available\\\": false\""
  check "a path is not a service name"                   2 tw service ../etc/passwd

  echo "-- cron (runs as root: reads /etc/cron.d without cron installed)"
  mkdir -p /etc/cron.d
  echo "0 3 * * * root /bin/true tw-it-job" > /etc/cron.d/tw-it
  echo "0 3 * * * root /bin/true" > /etc/cron.d/tw.bad
  check "tw cron"                                        0 tw cron
  has   "tw cron lists the cron.d job"                   sh -c "tw cron --json | grep -q tw-it-job"
  has   "a dotted cron.d name is warned about"          sh -c "tw cron 2>&1 >/dev/null | grep -q \"tw.bad is ignored by cron\""
  check "tw cron takes no arguments"                     2 tw cron extra
  rm -f /etc/cron.d/tw-it /etc/cron.d/tw.bad

  echo "-- updates"
  has   "tw updates exits 0 or 3 (3: security pending)"  sh -c "tw updates >/dev/null 2>&1; rc=\$?; [ \$rc = 0 ] || [ \$rc = 3 ]"
  has   "tw updates --json is available"                 sh -c "tw updates --json | grep -q \"\\\"available\\\": true\""
  touch /run/reboot-required
  check "a required reboot exits 3"                      3 tw updates
  rm -f /run/reboot-required
  check "tw updates takes no arguments"                  2 tw updates extra

  echo "-- docker (no daemon in this container)"
  check "tw docker without a socket exits 0"             0 tw docker
  has   "tw docker --json says unavailable"              sh -c "tw docker --json | grep -q \"\\\"available\\\": false\""

  echo "-- mcp"
  check "tw mcp install claude"                          0 tw mcp install claude
  has   "install prints the claude command"              sh -c "tw mcp install claude | grep -q -- \"claude mcp add toolwright -- tw mcp\""
  cat > /tmp/mcp-in <<MCP
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"it","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"sys","arguments":{}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"repos","arguments":{"fetch":true}}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"env","arguments":{"dir":"/etc"}}}
MCP
  check "tw mcp serves and exits 0 on disconnect"        0 sh -c "{ cat /tmp/mcp-in; sleep 3; } | tw mcp > /tmp/mcp-out"
  has   "tools/list has sys"                             grep -q "\"name\":\"sys\"" /tmp/mcp-out
  check "no write tools listed"                          1 grep -Eq "\"name\":\"(clean|kill|pull|prune)\"" /tmp/mcp-out
  check "stdout is only JSON-RPC"                        1 grep -qv "\"jsonrpc\":\"2.0\"" /tmp/mcp-out
  has   "fetch option refused as usage"                  grep -q "code.*usage" /tmp/mcp-out
  has   "env outside project_roots refused"            grep -q "outside \\[general\\] project_roots" /tmp/mcp-out
  has   "calls audited as mcp"                           grep -q "\"caller\":\"mcp\"" /root/.local/state/toolwright/audit.jsonl

  echo "-- audit"
  check "tw audit"                                       0 tw audit
  has   "viewer shows the clean run"                     sh -c "tw audit --tool clean --json | grep -q clean.apt-cache"
  has   "viewer shows MCP calls"                         sh -c "tw audit --caller mcp --json | grep -q mcp.sys"
  check "bad --caller is a usage error"                  2 tw audit --caller robot

  if [[ $fails -gt 0 ]]; then echo "$fails check(s) failed"; exit 1; fi
'
echo "==> $image: OK"

# A second container boots systemd as PID 1 (--privileged: the one place it
# is used), for what needs a real systemd: boot, services, timers, and a
# user's service read through sudo (journal matched by unit and uid). The
# binary is copied in, not mounted.
echo "==> $image: booted systemd"
name="tw-it-boot-$$"
docker run -d --rm --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock --name "$name" "$image" bash -c '
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq >/dev/null
  apt-get install -y -qq --no-install-recommends systemd systemd-sysv dbus dbus-user-session >/dev/null 2>&1
  exec /sbin/init' >/dev/null
trap 'docker stop -t 2 "$name" >/dev/null 2>&1 || true' EXIT
for _ in $(seq 1 120); do
  state=$(docker exec "$name" systemctl is-system-running 2>/dev/null || true)
  case "$state" in running|degraded) break ;; esac
  sleep 3
done
docker cp "$bin" "$name:/usr/local/bin/tw" >/dev/null
docker exec -i "$name" bash -euo pipefail <<'BOOTED'
  fails=0
  check() {
    local name=$1 want=$2; shift 2
    printf "  %-60s" "$name"
    set +e; out=$("$@" 2>&1); got=$?; set -e
    if [[ $got == "$want" ]]; then echo ok; else echo "FAIL (exit $got, want $want)"; echo "$out" | sed "s/^/      /"; fails=$((fails+1)); fi
  }
  has() { check "$1" 0 "${@:2}"; }

  echo "-- boot, service, cron on a real systemd"
  check "tw boot"                                        0 tw boot
  has   "tw boot --json is available"                    sh -c "tw boot --json | grep -q '\"available\": true'"
  has   "tw service exits 0 or 3"                        sh -c "tw service >/dev/null 2>&1; rc=\$?; [ \$rc = 0 ] || [ \$rc = 3 ]"
  has   "tw service --all lists systemd-journald"        sh -c "tw service --all --json | grep -q systemd-journald.service"
  has   "tw cron lists timers"                           sh -c "tw cron --json | grep -q '\"kind\": \"timer\"'"

  echo "-- a user's failed service, read through sudo"
  useradd -m tester
  loginctl enable-linger tester
  uid=$(id -u tester)
  for _ in $(seq 1 30); do systemctl is-active -q "user@$uid.service" && break; sleep 1; done
  systemd-run --user --machine=tester@.host --unit=twjob --quiet sh -c "echo tw-hello-from-job; exit 3" || true
  sleep 3
  # tw detects sudo by uid 0 plus SUDO_USER, which is what sudo sets.
  check "failed user unit exits 3"                       3 env SUDO_USER=tester tw service --user twjob.service
  has   "its own output (_SYSTEMD_USER_UNIT)"            sh -c "SUDO_USER=tester tw service --user twjob.service --json | grep -q tw-hello-from-job"
  has   "the user manager's message (USER_UNIT)"         sh -c "SUDO_USER=tester tw service --user twjob.service --json | grep -q \"Failed with result\""
  has   "the --user list counts it"                      sh -c "SUDO_USER=tester tw service --user --json | grep -q twjob.service"
  check "--user as root without sudo is a usage error"   2 tw service --user
  echo "  (info) tester without sudo sees this many of the job's lines:" \
    "$(runuser -u tester -- env XDG_RUNTIME_DIR=/run/user/$uid tw service --user twjob.service --json 2>/dev/null | grep -c tw-hello-from-job || true)"

  if [[ $fails -gt 0 ]]; then echo "$fails check(s) failed"; exit 1; fi
BOOTED
echo "==> $image: booted OK"
