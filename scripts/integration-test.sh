#!/usr/bin/env bash
# Run every command (v1.0 to v1.2) inside a throwaway container, including the real
# kill/delete paths that must never run on a developer's machine.
#
#   scripts/integration-test.sh debian:12 [path/to/static/tw]
#
# The binary (default bin/tw, built by `make build` with CGO_ENABLED=0) is
# mounted read-only. The container is removed afterwards (--rm). It installs
# git, netcat and curl from the distro archive, so it needs network access.
set -euo pipefail

image="${1:?usage: $0 <image> [binary]}"
bin="$(realpath "${2:-bin/tw}")"
[[ -x "$bin" ]] || { echo "no executable at $bin (run: make build)" >&2; exit 1; }

echo "==> $image: integration tests"
docker run --rm -v "$bin:/usr/local/bin/tw:ro" "$image" bash -euo pipefail -c '
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq >/dev/null
  apt-get install -y -qq --no-install-recommends git netcat-openbsd ca-certificates curl >/dev/null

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

  # ---------------------------------------------------------------- v1.2
  # This whole script is one single-quoted string, so a literal single
  # quote is written as ${sq}.
  sq=$(printf "\047")

  echo "-- logs"
  check "tw logs a file"                                 0 tw logs -n 5 /var/log/dpkg.log
  has   "tw logs --json has entries"                     sh -c "tw logs --json -n 1 /var/log/dpkg.log | grep -q \"\\\"entries\\\"\""
  check "tw logs on a missing file is not_found"         1 tw logs /nonexistent/x.log
  check "tw logs a unit without systemd: warning, exit 0" 0 tw logs unit:nginx
  check "tw logs -f stops cleanly on Ctrl-C"             0 timeout --preserve-status -s INT 1 tw logs -f /var/log/dpkg.log

  echo "-- ssh"
  check "tw ssh without ~/.ssh"                          0 tw ssh
  mkdir -m 755 /root/.ssh
  check "tw ssh: ~/.ssh open to others exits 3"          3 tw ssh
  chmod 700 /root/.ssh
  check "tw ssh: ~/.ssh 0700 exits 0"                    0 tw ssh
  printf "%s\n" "-----BEGIN OPENSSH PRIVATE KEY-----" "x" "-----END OPENSSH PRIVATE KEY-----" > /root/.ssh/id_x
  chmod 644 /root/.ssh/id_x
  check "tw ssh: a group-readable private key exits 3"   3 tw ssh
  has   "tw ssh never prints key material"               sh -c "! tw ssh --json 2>&1 | grep -q \"BEGIN OPENSSH\""
  rm -f /root/.ssh/id_x

  echo "-- net / dns / http / version --check (local targets only)"
  check "tw net --local"                                 0 tw net --local
  has   "net --local skips remote checks"                sh -c "tw net --local --json | grep -q \"\\\"local\\\": true\""
  check "dns: no resolver reachable exits 1"             1 tw dns example.com --resolver 127.0.0.1:9 --type a --timeout 1s
  check "dns: a URL is a usage error"                    2 tw dns https://example.com/
  check "http: refused connection exits 3"               3 tw http http://127.0.0.1:9/ --timeout 2s
  check "http: POST is a usage error"                    2 tw http http://127.0.0.1:9/ --method POST
  has   "version without --check stays offline"          sh -c "! tw version --json | grep -q \"\\\"check\\\"\""

  echo "-- save / run / saved"
  check "tw save"                                        0 tw save itest-echo "printf %s {msg}" --description integration
  has   "run passes a hostile value literally"           sh -c "test \"\$(tw run itest-echo \"msg=${sq}; touch /tmp/pwned; ${sq}\" 2>/dev/null)\" = \"${sq}; touch /tmp/pwned; ${sq}\""
  has   "nothing extra ran"                              test ! -e /tmp/pwned
  has   "commands.toml is 0600"                          sh -c "test \"\$(stat -c %a /root/.config/toolwright/commands.toml)\" = 600"
  check "placeholder in single quotes is refused"        2 tw save itest-bad "echo ${sq}{x}${sq}"
  check "tw save a failing command"                      0 tw save itest-fail "exit {code}"
  check "tw run exits with the command status"           7 tw run itest-fail code=7
  check "tw run with a missing value is usage"           2 tw run itest-fail
  check "tw save replace without tty/--yes refuses"      5 tw save itest-fail "exit 0"
  has   "tw saved lists it"                              sh -c "tw saved --json | grep -q \"\\\"name\\\": \\\"itest-echo\\\"\""
  check "tw saved rm --dry-run"                          0 tw saved rm itest-echo --dry-run
  has   "still saved after dry run"                      sh -c "tw saved --json | grep -q itest-echo"
  check "tw saved rm --yes"                              0 tw saved rm itest-echo --yes
  check "tw saved rm of a missing name is not_found"     1 tw saved rm itest-echo --yes

  echo "-- history"
  printf "#1700000000\ndocker ps\n#1700000100\nls -la\n" > /tmp/itest-hist
  has   "history filters bash history"                   sh -c "HISTFILE=/tmp/itest-hist tw history --list docker | grep -qx \"docker ps\""
  has   "history --json, newest first"                   sh -c "HISTFILE=/tmp/itest-hist tw history --json | grep -q \"\\\"command\\\": \\\"ls -la\\\"\""

  echo "-- proc kill"
  # A copied sleep with a unique name: as root, "tw proc kill sleep" would
  # hit every sleep in the container.
  cp "$(command -v sleep)" /tmp/tw-int-sleeper
  /tmp/tw-int-sleeper 300 & spid=$!
  /tmp/tw-int-sleeper 300 & spid2=$!
  sleep 0.3
  check "tw proc kill <pid> --dry-run"                   0 tw proc kill $spid --dry-run
  has   "sleeper alive after dry run"                    kill -0 $spid
  check "tw proc kill without tty/--yes refuses"         5 tw proc kill $spid
  has   "sleeper alive after refusal"                    kill -0 $spid
  check "tw proc kill <pid> --yes"                       0 tw proc kill $spid --yes
  wait $spid 2>/dev/null || true
  has   "sleeper is gone"                                sh -c "! kill -0 $spid 2>/dev/null"
  check "tw proc kill <name> --yes"                      0 tw proc kill tw-int-sleeper --yes
  wait $spid2 2>/dev/null || true
  has   "second sleeper is gone"                         sh -c "! kill -0 $spid2 2>/dev/null"
  check "tw proc kill 1 --yes is refused (nothing run)"  0 tw proc kill 1 --yes
  has   "pid 1 still running"                            kill -0 1
  check "tw proc kill unknown name"                      1 tw proc kill no-such-proc-xyz --yes

  echo "-- repos prune"
  git init -q --bare /tmp/origin.git
  git clone -q /tmp/origin.git /root/prune/app 2>/dev/null
  cd /root/prune/app
  git commit -q --allow-empty -m init && git push -q -u origin main
  git remote set-head origin main
  # merged has a commit of its own that main has merged; develop (protected)
  # points at the same commit; fresh sits at the tip of main with no commits
  # of its own, so prune must leave it alone.
  git checkout -q -b merged && git commit -q --allow-empty -m work && git checkout -q main
  git branch develop merged
  git merge -q --no-ff -m "merge work" merged && git push -q origin main
  git branch fresh
  git checkout -q -b wip && git commit -q --allow-empty -m wip && git checkout -q main
  cd /
  check "tw repos prune --dry-run"                       0 tw repos prune /root/prune --dry-run
  has   "merged branch kept by dry run"                  git -C /root/prune/app rev-parse -q --verify refs/heads/merged
  check "tw repos prune without tty/--yes refuses"       5 tw repos prune /root/prune
  check "tw repos prune --yes"                           0 tw repos prune /root/prune --yes
  has   "merged branch deleted"                          sh -c "! git -C /root/prune/app rev-parse -q --verify refs/heads/merged"
  has   "protected and unmerged branches kept"           sh -c "git -C /root/prune/app rev-parse -q --verify refs/heads/develop && git -C /root/prune/app rev-parse -q --verify refs/heads/wip"
  has   "new branch without commits kept"                git -C /root/prune/app rev-parse -q --verify refs/heads/fresh
  has   "remote untouched"                               git --git-dir=/tmp/origin.git rev-parse -q --verify refs/heads/main

  echo "-- clean: thumbnails, trash"
  mkdir -p /root/.cache/thumbnails/normal && head -c 64K /dev/urandom > /root/.cache/thumbnails/normal/a.png
  T=/root/.local/share/Trash; mkdir -p $T/files $T/info
  echo old > $T/files/old.txt
  printf "[Trash Info]\nPath=/root/old.txt\nDeletionDate=%s\n" "$(date -d "-40 days" +%Y-%m-%dT%H:%M:%S)" > $T/info/old.txt.trashinfo
  check "tw clean (user categories) --yes"               0 tw clean --skip apt,packages,kernels,journal,snaps,docker --yes
  has   "thumbnails cache removed"                       test ! -e /root/.cache/thumbnails
  has   "trash is not a default category"                test -e $T/files/old.txt
  check "tw clean --only trash --dry-run"                0 tw clean --only trash --dry-run
  has   "trash kept by dry run"                          test -e $T/files/old.txt
  has   "tw clean --only trash --yes"                    sh -c "tw clean --only trash --json --yes | grep -q clean.trash.old.txt"
  has   "old trash item and its .trashinfo removed"      sh -c "test ! -e $T/files/old.txt && test ! -e $T/info/old.txt.trashinfo"

  echo "-- dupes"
  D=$(mktemp -d); head -c 2M /dev/urandom > $D/a.bin; cp $D/a.bin $D/b.bin
  has   "tw dupes finds the copy"                        sh -c "tw dupes $D --json | grep -q \"\\\"duplicate_files\\\": 1\""
  check "tw dupes --delete --yes"                        0 tw dupes $D --delete --yes
  has   "--yes deletes nothing (copies are opt-in)"      sh -c "test -e $D/a.bin && test -e $D/b.bin"

  echo "-- snapshot"
  check "tw snapshot base"                               0 tw snapshot base
  check "snapshot diff --check right after saving"       0 tw snapshot diff base --check
  has   "tw snapshot list shows it"                      sh -c "tw snapshot list --json | grep -q \"\\\"name\\\": \\\"base\\\"\""
  check "invalid snapshot name"                          2 tw snapshot ../x
  nc -lk 127.0.0.1 4568 >/dev/null 2>&1 & snapnc=$!
  sleep 0.5
  check "snapshot diff --check sees a new port"          3 tw snapshot diff base --check
  kill $snapnc; wait $snapnc 2>/dev/null || true
  check "tw snapshot rm --dry-run"                       0 tw snapshot rm base --dry-run
  has   "snapshot kept by dry run"                       sh -c "ls /root/.local/state/toolwright/snapshots/*-base.json"
  check "tw snapshot rm without tty/--yes refuses"       5 tw snapshot rm base
  check "tw snapshot rm --yes"                           0 tw snapshot rm base --yes
  has   "snapshot gone"                                  sh -c "! ls /root/.local/state/toolwright/snapshots/*-base.json 2>/dev/null"

  echo "-- share (loopback only)"
  shareurl() { for i in $(seq 50); do grep -q "\"url\"" "$1" 2>/dev/null && break; sleep 0.1; done; grep -o "http://[^\"]*" "$1"; }
  echo shared-content > /tmp/sharefile; echo hi > /tmp/small
  check "share refuses --bind 0.0.0.0"                   2 tw share /tmp/sharefile --bind 0.0.0.0
  check "share refuses --bind ::ffff:0.0.0.0"            2 tw share /tmp/sharefile --bind ::ffff:0.0.0.0
  mkdir -p /tmp/zd && echo a > /tmp/zd/a && echo s > /tmp/zd/.env
  check "share of a folder --dry-run"                    0 tw share /tmp/zd --bind 127.0.0.1 --dry-run
  tw share /tmp/sharefile --bind 127.0.0.1 --json --once --expire 30s > /tmp/share.json 2>/dev/null & sharepid=$!
  url=$(shareurl /tmp/share.json)
  has   "share: no token is a 404"                       sh -c "curl -s -o /dev/null -w %{http_code} ${url%/*/}/sharefile | grep -qx 404"
  has   "share: download with the token"                 sh -c "curl -s $url | grep -qx shared-content"
  set +e; wait $sharepid; rc=$?; set -e
  has   "share --once exits 0 after one download"        test "$rc" = 0
  tw share /tmp/sharefile --bind 127.0.0.1 --json --pin --expire 30s > /tmp/pin.json 2>/dev/null & pinpid=$!
  url=$(shareurl /tmp/pin.json); pin=$(grep -o "\"pin\": \"[0-9]*\"" /tmp/pin.json | grep -o "[0-9]\{6\}")
  has   "share --pin: nothing without the PIN"           sh -c "! curl -s $url | grep -q shared-content"
  has   "share --pin: file after the PIN"                sh -c "curl -s -c /tmp/jar --data pin=$pin ${url}pin >/dev/null && curl -s -b /tmp/jar $url | grep -qx shared-content"
  kill $pinpid; set +e; wait $pinpid; rc=$?; set -e
  has   "share stopped by SIGTERM exits 0"               test "$rc" = 0
  tw share --receive /tmp/inbox --bind 127.0.0.1 --json --max-size 10 --expire 30s > /tmp/recv.json 2>/dev/null & recvpid=$!
  url=$(shareurl /tmp/recv.json)
  has   "receive: traversal name lands in the folder"    sh -c "curl -s -o /dev/null -F \"file=@/tmp/small;filename=../../evil.txt\" $url && test -f /tmp/inbox/evil.txt && test ! -e /evil.txt && test ! -e /tmp/evil.txt"
  has   "receive: a clash gets (1)"                      sh -c "curl -s -o /dev/null -F \"file=@/tmp/small;filename=evil.txt\" $url && test -f \"/tmp/inbox/evil (1).txt\""
  has   "receive: files are 0600"                        sh -c "stat -c %a /tmp/inbox/evil.txt | grep -qx 600"
  has   "receive: over --max-size is 413"                sh -c "curl -s -o /dev/null -w %{http_code} -F \"file=@/tmp/sharefile;filename=big.txt\" $url | grep -qx 413"
  has   "receive: no partial file left"                  test ! -e /tmp/inbox/big.txt
  kill $recvpid; wait $recvpid 2>/dev/null || true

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

  echo "-- logs on a real journal"
  has   "tw logs a unit"                                 sh -c "tw logs --plain -n 5 systemd-journald | grep -q \"systemd-journald |\""
  has   "tw logs --user twjob through sudo"              sh -c "SUDO_USER=tester tw logs --user --json twjob.service | grep -q tw-hello-from-job"
  check "tw logs -f on a unit stops cleanly on Ctrl-C"   0 timeout --preserve-status -s INT 2 tw logs -f -n 1 unit:systemd-journald

  if [[ $fails -gt 0 ]]; then echo "$fails check(s) failed"; exit 1; fi
BOOTED
echo "==> $image: booted OK"
