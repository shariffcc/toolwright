#!/bin/bash
# Extra fact checks that need no booted systemd. Plain --rm containers, no
# bind mounts, no --privileged. Output goes to the directory given as $1.
set -u
out=${1:?usage: extra.sh <output dir>}
mkdir -p "$out"

# 1. Which file marks the last `apt update`? List files keep the server's
#    Last-Modified time as mtime, so they cannot be used.
docker run --rm ubuntu:24.04 bash -c '
st(){ for p in /var/lib/apt/lists /var/lib/apt/lists/partial /var/lib/apt/lists/lock /var/cache/apt/pkgcache.bin /var/lib/apt/periodic/update-success-stamp; do printf "%-50s %s\n" $p "$(stat -c %y $p 2>/dev/null || echo missing)"; done; }
echo "== before update"; st
apt-get update -qq >/dev/null; echo "== after update 1"; st
sleep 61; apt-get update -qq >/dev/null; echo "== after update 2, nothing new"; st' > "$out/apt-stamp.txt" 2>&1

# 2. Phased updates: try to make apt hold them back and print the
#    "deferred due to phasing" section.
for img in ubuntu:22.04 ubuntu:24.04; do
	docker run --rm "$img" bash -c 'apt-get update -qq >/dev/null
echo "--- apt $(dpkg-query -W -f="\${Version}" apt)"
apt-get -s -o APT::Get::Never-Include-Phased-Updates=true dist-upgrade' > "$out/phasing-${img/:/-}.txt" 2>&1
done

# 3. Docker stats: one-shot vs stream=false, against the host daemon and a
#    throwaway busy container.
docker run -d --rm --name twfact-stats debian:12 sh -c 'while :; do :; done' >/dev/null
sleep 2
curl -s --unix-socket /var/run/docker.sock 'http://d/containers/twfact-stats/stats?stream=false&one-shot=true' > "$out/stats-one-shot.json"
curl -s --unix-socket /var/run/docker.sock 'http://d/containers/twfact-stats/stats?stream=false' > "$out/stats-stream-false.json"
docker stop -t 0 twfact-stats >/dev/null
