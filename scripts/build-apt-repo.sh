#!/usr/bin/env bash
# Build the signed APT repository (PLAN.md §7) into an output folder,
# normally _site/ next to the website:
#
#   scripts/build-apt-repo.sh <out-dir>                  # every published GitHub release (needs gh)
#   scripts/build-apt-repo.sh <out-dir> --from-dir dist  # the .debs in one local folder (snapshot tests)
#
# Signing key, from the environment (GitHub Actions secrets in pages.yml):
#   APT_GPG_PRIVATE_KEY   ASCII-armored private key (required)
#   APT_GPG_PASSPHRASE    its passphrase (empty if the key has none)
#
# Output:
#   <out>/dists/stable/{Release,InRelease,Release.gpg}
#   <out>/dists/stable/main/binary-{amd64,arm64}/Packages{,.gz}
#   <out>/pool/main/t/toolwright/*.deb
#   <out>/key.gpg   the ASCII-armored public key users download
#
# The whole repo is rebuilt from scratch every time (apt-ftparchive is
# stateless), because every Pages deploy replaces the whole site.
# It fails when a release lacks checksums.txt or its amd64/arm64 .deb, or
# when a .deb does not match checksums.txt. The private key is imported into
# a throwaway GNUPGHOME that is deleted on exit; nothing private is written
# to <out-dir>.
set -euo pipefail

repo="${TW_GITHUB_REPO:-shariffcc/toolwright}"
archs=(amd64 arm64)

die() { echo "build-apt-repo: $*" >&2; exit 1; }

out="${1:?usage: $0 <out-dir> [--from-dir <dir>]}"
from_dir=""
if [[ $# -ge 2 ]]; then
  [[ "$2" == "--from-dir" && $# -eq 3 ]] || die "usage: $0 <out-dir> [--from-dir <dir>]"
  from_dir="$3"
fi

[[ -n "${APT_GPG_PRIVATE_KEY:-}" ]] || die "APT_GPG_PRIVATE_KEY is not set"
command -v apt-ftparchive >/dev/null || die "apt-ftparchive not found (install apt-utils)"
command -v gpg >/dev/null || die "gpg not found"

work="$(mktemp -d)"
export GNUPGHOME="$work/gnupg"
mkdir -m 700 "$GNUPGHOME"
# Runs on every exit, success or failure: the imported key never outlives us.
trap 'gpgconf --kill gpg-agent >/dev/null 2>&1 || true; rm -rf "$work"' EXIT

# check_release <dir> <label>: the folder must hold checksums.txt and one
# amd64 and one arm64 .deb, and every .deb must match its checksum line.
check_release() {
  local dir="$1" label="$2" arch deb sum
  [[ -f "$dir/checksums.txt" ]] || die "$label: checksums.txt is missing"
  for arch in "${archs[@]}"; do
    compgen -G "$dir/toolwright_*_${arch}.deb" >/dev/null || die "$label: no ${arch} .deb"
  done
  for deb in "$dir"/toolwright_*.deb; do
    sum="$(awk -v f="$(basename "$deb")" '$2 == f { print $1 }' "$dir/checksums.txt")"
    [[ -n "$sum" ]] || die "$label: $(basename "$deb") is not in checksums.txt"
    echo "$sum  $deb" | sha256sum --check --quiet - || die "$label: $(basename "$deb") does not match checksums.txt"
  done
}

pool="$out/pool/main/t/toolwright"
rm -rf "$out/dists" "$out/pool" "$out/key.gpg"
mkdir -p "$pool"

if [[ -n "$from_dir" ]]; then
  check_release "$from_dir" "$from_dir"
  cp "$from_dir"/toolwright_*.deb "$pool/"
else
  command -v gh >/dev/null || die "gh not found"
  # Published releases only: drafts are excluded (their assets may not be
  # final), and so are pre-releases (this is the "stable" suite).
  # Capture first: in `mapfile < <(gh ...)` a failing gh (auth, network)
  # would silently read as "no releases".
  list="$(gh release list --repo "$repo" --exclude-drafts --exclude-pre-releases \
    --limit 1000 --json tagName --jq '.[].tagName')" || die "gh release list failed for $repo"
  mapfile -t tags <<<"$list"
  [[ -n "$list" && ${#tags[@]} -gt 0 ]] || die "no published releases in $repo"
  for tag in "${tags[@]}"; do
    echo "==> $tag"
    gh release download "$tag" --repo "$repo" --dir "$work/rel/$tag" \
      --pattern checksums.txt --pattern 'toolwright_*.deb'
    check_release "$work/rel/$tag" "$tag"
    cp "$work/rel/$tag"/toolwright_*.deb "$pool/"
  done
fi

# Package indexes, one per architecture. apt-ftparchive is run from $out so
# the Filename: fields are relative to the repo root (pool/main/...).
for arch in "${archs[@]}"; do
  dir="$out/dists/stable/main/binary-$arch"
  mkdir -p "$dir"
  (cd "$out" && apt-ftparchive --arch "$arch" packages pool) >"$dir/Packages"
  gzip -9nk "$dir/Packages"
  [[ -s "$dir/Packages" ]] || die "no $arch packages in the index"
done

(cd "$out/dists/stable" && apt-ftparchive \
  -o APT::FTPArchive::Release::Origin=Toolwright \
  -o APT::FTPArchive::Release::Label=Toolwright \
  -o APT::FTPArchive::Release::Suite=stable \
  -o APT::FTPArchive::Release::Codename=stable \
  -o APT::FTPArchive::Release::Architectures="${archs[*]}" \
  -o APT::FTPArchive::Release::Components=main \
  -o APT::FTPArchive::Release::Description="Toolwright (tw) packages" \
  release .) >"$work/Release"
mv "$work/Release" "$out/dists/stable/Release"

# Import the key and sign. The passphrase goes through a file in the
# throwaway GNUPGHOME (mode 0600), never on a command line where `ps` sees it.
printf '%s\n' "$APT_GPG_PRIVATE_KEY" | gpg --batch --quiet --import
keyid="$(gpg --batch --with-colons --list-secret-keys | awk -F: '$1 == "fpr" { print $10; exit }')"
[[ -n "$keyid" ]] || die "APT_GPG_PRIVATE_KEY holds no secret key"
pass="$GNUPGHOME/pass"
(umask 077 && printf '%s' "${APT_GPG_PASSPHRASE:-}" >"$pass")
sign() {
  gpg --batch --yes --pinentry-mode loopback --passphrase-file "$pass" \
    --local-user "$keyid" --digest-algo SHA512 "$@"
}
sign --clearsign --output "$out/dists/stable/InRelease" "$out/dists/stable/Release"
sign --armor --detach-sign --output "$out/dists/stable/Release.gpg" "$out/dists/stable/Release"
gpg --batch --armor --export "$keyid" >"$out/key.gpg"

echo "APT repository built in $out ($(find "$pool" -name '*.deb' | wc -l) packages, key $keyid)"
