#!/usr/bin/env bash
# Fail if any Debian/Ubuntu package ships /usr/bin/tw or /usr/bin/toolwright
# (PLAN.md §7). Runs apt-file inside a throwaway container; needs network.
#
#   scripts/check-name-collision.sh debian:12
set -euo pipefail

image="${1:?usage: $0 <image>}"
echo "==> $image: searching package contents for /usr/bin/tw and /usr/bin/toolwright"
docker run --rm "$image" bash -euo pipefail -c '
  export DEBIAN_FRONTEND=noninteractive
  if grep -qi ubuntu /etc/os-release; then
    sed -i "s/^Components: main.*/Components: main restricted universe multiverse/" /etc/apt/sources.list.d/ubuntu.sources
  else
    sed -i "s/^Components: main.*/Components: main contrib non-free non-free-firmware/" /etc/apt/sources.list.d/debian.sources
  fi
  apt-get update -qq >/dev/null
  apt-get install -y -qq apt-file >/dev/null
  apt-file update >/dev/null 2>&1
  hits=$(apt-file search --regexp "^/usr/bin/(tw|toolwright)$" || true)
  if [ -n "$hits" ]; then
    echo "collision found:"; echo "$hits"; exit 1
  fi
  echo "  no package ships /usr/bin/tw or /usr/bin/toolwright"
'
