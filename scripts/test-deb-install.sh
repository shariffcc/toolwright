#!/usr/bin/env bash
# Install the built .deb into a fresh container and check it works.
#
#   scripts/test-deb-install.sh debian:12 [dist-dir]
#
# Nothing is installed on the host: everything happens inside a throwaway
# container (--rm), with dist/ mounted read-only.
set -euo pipefail

image="${1:?usage: $0 <image> [dist-dir]}"
dist="$(cd "${2:-dist}" && pwd)"

arch="$(dpkg --print-architecture 2>/dev/null || echo amd64)"
deb="$(cd "$dist" && ls toolwright_*_"$arch".deb 2>/dev/null | head -1)"
if [[ -z "$deb" ]]; then
  echo "no toolwright_*_${arch}.deb in $dist (run: make release-snapshot)" >&2
  exit 1
fi

echo "==> $image: installing $deb"
docker run --rm -v "$dist:/dist:ro" -e DEB="/dist/$deb" "$image" bash -euo pipefail -c '
  check() { printf "  %-55s" "$1"; shift; if out=$("$@" 2>&1); then echo ok; else echo FAIL; echo "$out"; exit 1; fi; }

  # Minimized images (e.g. ubuntu:24.04) tell dpkg to skip /usr/share/man and
  # docs. Drop that rule so we test what the package ships, as on a real install.
  rm -f /etc/dpkg/dpkg.cfg.d/excludes

  # dpkg -i needs no network: the package has no dependencies.
  check "dpkg -i"                         dpkg -i "$DEB"
  check "tw on PATH is /usr/bin/tw"       test "$(command -v tw)" = /usr/bin/tw
  check "toolwright symlink -> tw"        test "$(readlink /usr/bin/toolwright)" = /usr/bin/tw
  check "tw version"                      tw version
  check "toolwright version"              toolwright version
  check "tw version --json is ok:true"    sh -c "tw version --json | grep -q \"\\\"ok\\\": true\""
  check "unknown command exits 2"         sh -c "tw nope >/dev/null 2>&1; test \$? -eq 2"
  check "man page tw.1.gz"                test -s /usr/share/man/man1/tw.1.gz
  check "man page toolwright.1.gz"        test -e /usr/share/man/man1/toolwright.1.gz
  check "man page valid gzip"             gzip -t /usr/share/man/man1/tw.1.gz
  check "bash completion (tw)"            test -s /usr/share/bash-completion/completions/tw
  check "bash completion (toolwright)"    test -s /usr/share/bash-completion/completions/toolwright
  check "bash completion loads"           bash -c "source /usr/share/bash-completion/completions/tw && complete -p tw"
  check "zsh completions"                 test -s /usr/share/zsh/vendor-completions/_tw
  check "fish completions"                test -s /usr/share/fish/vendor_completions.d/tw.fish
  check "copyright file"                  test -s /usr/share/doc/toolwright/copyright
  check "package declares no Depends"     sh -c "test -z \"\$(dpkg-deb -f \"\$DEB\" Depends)\""
  check "dpkg -r removes cleanly"         dpkg -r toolwright
  check "binary gone after removal"       sh -c "! test -e /usr/bin/tw && ! test -e /usr/bin/toolwright"

  echo "  installed version: $(dpkg-deb -f "$DEB" Version)"
'
echo "==> $image: OK"
