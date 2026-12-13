#!/bin/bash
# Host side: boots one --rm --privileged container with systemd as PID 1
# (no bind mounts), feeds inside.sh over stdin, saves the output.
# Usage: run.sh <image> <output dir>  (keep the output dir outside the repo)
set -u
image=${1:?usage: run.sh <image> <output dir>}
outdir=${2:?usage: run.sh <image> <output dir>}
mkdir -p "$outdir"
here=$(cd "$(dirname "$0")" && pwd)
name="twfact-$(echo "$image" | tr ':.' '--')"
out="$outdir/out-$(echo "$image" | tr ':' '-').txt"

docker run -d --rm --privileged --cgroupns=private --name "$name" \
	--tmpfs /run --tmpfs /run/lock "$image" bash -c '
export DEBIAN_FRONTEND=noninteractive
rm -f /etc/dpkg/dpkg.cfg.d/excludes
apt-get update -qq >/dev/null
apt-get install -y -qq --no-install-recommends systemd systemd-sysv dbus dbus-user-session \
  cron openssh-server openssh-client sshpass procps >/dev/null 2>&1
exec /sbin/init' >/dev/null || exit 1

# Wait for systemd to be up (installing packages takes a while).
for _ in $(seq 1 120); do
	state=$(docker exec "$name" systemctl is-system-running 2>/dev/null)
	case "$state" in running|degraded) break ;; esac
	sleep 3
done
docker exec -i "$name" bash -s < "$here/inside.sh" > "$out" 2>&1
docker stop "$name" >/dev/null
echo "done $image -> $out ($(wc -l < "$out") lines)"
