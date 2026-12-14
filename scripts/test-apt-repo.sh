#!/usr/bin/env bash
# Build the APT repo from local .debs with a throwaway GPG key and install
# toolwright from it in a fresh container (PLAN.md §7, "CI test"):
#
#   scripts/test-apt-repo.sh debian:12 [dist-dir]
#
# Nothing touches the host: the script and the .debs are streamed into a
# --rm container as a tar on stdin (no bind mounts), and the key is generated
# inside it and dies with it.
set -euo pipefail

image="${1:?usage: $0 <image> [dist-dir]}"
dist="${2:-dist}"
root="$(cd "$(dirname "$0")/.." && pwd)"

compgen -G "$dist/toolwright_*.deb" >/dev/null || { echo "no .debs in $dist (run: make release-snapshot)" >&2; exit 1; }

echo "==> $image: APT repo from $dist"
# GNU tar applies --transform to every member, so it is anchored to the
# release files' names: they land under dist/, the script stays in scripts/.
tar -C "$root" -cf - \
  --transform 's,^checksums,dist/checksums,;s,^toolwright_,dist/toolwright_,' \
  scripts/build-apt-repo.sh \
  -C "$(cd "$dist" && pwd)" checksums.txt $(cd "$dist" && ls toolwright_*.deb) |
docker run -i --rm "$image" bash -euo pipefail -c '
  mkdir /w && tar -C /w -xf -
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq && apt-get install -y -qq apt-utils gnupg >/dev/null

  # Throwaway signing key with a passphrase, exported like the Actions secret.
  export GNUPGHOME=$(mktemp -d)
  gpg --batch --pinentry-mode loopback --passphrase test-pass --quick-gen-key "Toolwright Test <apt-test@invalid>" ed25519 sign never
  export APT_GPG_PASSPHRASE=test-pass
  export APT_GPG_PRIVATE_KEY="$(gpg --batch --pinentry-mode loopback --passphrase test-pass --armor --export-secret-keys)"
  unset GNUPGHOME

  bash /w/scripts/build-apt-repo.sh /w/out --from-dir /w/dist

  # What a user does (PLAN.md §7), with file: instead of https:.
  gpg --dearmor -o /usr/share/keyrings/toolwright.gpg </w/out/key.gpg
  echo "deb [signed-by=/usr/share/keyrings/toolwright.gpg] file:/w/out stable main" >/etc/apt/sources.list.d/toolwright.list
  apt-get update -qq -o Dir::Etc::sourcelist=/etc/apt/sources.list.d/toolwright.list -o Dir::Etc::sourceparts=-
  apt-get install -y -qq toolwright >/dev/null
  tw version
  test "$(readlink /usr/bin/toolwright)" = /usr/bin/tw

  # A repo whose signed index was changed must be refused: break the first
  # SHA256 line inside InRelease (the signature then no longer matches).
  cp -r /w/out /w/bad && rm /w/bad/dists/stable/Release /w/bad/dists/stable/Release.gpg
  sed -i "/^SHA256:/{n;s/^ [0-9a-f]/ x/}" /w/bad/dists/stable/InRelease
  cmp -s /w/out/dists/stable/InRelease /w/bad/dists/stable/InRelease && { echo "FAIL: tamper step changed nothing"; exit 1; }
  echo "deb [signed-by=/usr/share/keyrings/toolwright.gpg] file:/w/bad stable main" >/etc/apt/sources.list.d/bad.list
  rc=0
  apt-get update -o Dir::Etc::sourcelist=/etc/apt/sources.list.d/bad.list -o Dir::Etc::sourceparts=- >/tmp/bad.out 2>&1 || rc=$?
  if ! grep -qiE "BADSIG|signatures were invalid|not signed|Hash Sum mismatch" /tmp/bad.out; then
    echo "FAIL: tampered repo accepted (apt-get update exit $rc)"; cat /tmp/bad.out; exit 1
  fi
  echo "tampered repo refused (apt-get update exit $rc)"
  echo "apt repo OK on $(. /etc/os-release && echo "$PRETTY_NAME")"
'
