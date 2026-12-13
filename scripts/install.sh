#!/bin/sh
# Toolwright installer for Debian and Ubuntu (amd64, arm64).
#
#   curl -fsSL https://raw.githubusercontent.com/shariffcc/toolwright/main/scripts/install.sh | sh
#
# It downloads the .deb for this machine from the GitHub release, checks it
# against the release's checksums.txt, and installs it with apt, which gives
# you /usr/bin/tw and /usr/bin/toolwright.
#
# If /usr/bin/tw already exists and is not from the toolwright package,
# nothing of it is touched: the installer puts the binary at
# /usr/local/bin/toolwright instead (from the release tarball, also
# checksum-verified) and tells you to use `toolwright`.
#
# Environment:
#   TW_VERSION      version to install, e.g. 1.0.0 (default: latest release)
#   TW_INSTALL_DIR  where the toolwright-only binary goes (default /usr/local/bin)
#   TW_BASE_URL     where release assets live (for testing against a local
#                   dist/ directory, e.g. file:///dist); needs TW_VERSION
set -eu

repo="shariffcc/toolwright"
base_url="${TW_BASE_URL:-https://github.com/$repo/releases/download}"
install_dir="${TW_INSTALL_DIR:-/usr/local/bin}"

say() { printf '%s\n' "toolwright: $*" >&2; }
die() { say "error: $*"; exit 1; }

# Everything runs from main, called on the last line, so a download cut off
# halfway through `curl | sh` runs nothing.
main() {

# --- environment checks ----------------------------------------------------

[ "$(uname -s)" = Linux ] || die "only Linux is supported (Debian 12+, Ubuntu 22.04+)"
command -v dpkg >/dev/null 2>&1 && command -v apt-get >/dev/null 2>&1 ||
	die "dpkg/apt not found: this installer is for Debian and Ubuntu (use the tarball from https://github.com/$repo/releases)"
command -v sha256sum >/dev/null 2>&1 || die "sha256sum not found (install coreutils)"

arch="$(dpkg --print-architecture)"
case "$arch" in
amd64 | arm64) ;;
*) die "no release for architecture '$arch' (amd64 and arm64 only)" ;;
esac

if [ "${base_url#file://}" != "$base_url" ]; then
	fetch() { cp "${1#file://}" "$2"; } # local dist/ (tests)
elif command -v curl >/dev/null 2>&1; then
	fetch() { curl -fsSL --proto '=https' --retry 3 -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
	fetch() { wget -q -O "$2" "$1"; }
else
	die "curl or wget is needed"
fi

if [ "$(id -u)" -eq 0 ]; then
	as_root() { "$@"; }
elif command -v sudo >/dev/null 2>&1; then
	as_root() { sudo "$@"; }
else
	die "run as root, or install sudo"
fi

# --- version ----------------------------------------------------------------

version="${TW_VERSION:-}"
if [ -z "$version" ]; then
	[ -z "${TW_BASE_URL:-}" ] || die "TW_BASE_URL needs TW_VERSION"
	command -v curl >/dev/null 2>&1 || die "finding the latest release needs curl (or set TW_VERSION)"
	# /releases/latest redirects to /releases/tag/vX.Y.Z (drafts are skipped).
	latest="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest")" ||
		die "could not reach GitHub to find the latest release"
	version="${latest##*/}"
	case "$version" in
	v[0-9]*) ;;
	*) die "no published release found (set TW_VERSION to pick one)" ;;
	esac
fi
version="${version#v}" # asset names have no "v"
tag="v$version"

# --- is /usr/bin/tw ours? ---------------------------------------------------

# Decide by package ownership, never by running the unknown program.
mode=deb
if [ -e /usr/bin/tw ] || [ -L /usr/bin/tw ]; then
	owner="$(dpkg-query -S /usr/bin/tw 2>/dev/null | cut -d: -f1 || true)"
	if [ "$owner" != toolwright ]; then
		mode=toolwright-only
	fi
fi

# --- download and verify ----------------------------------------------------

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
trap 'exit 130' INT TERM
# apt reads the .deb as the unprivileged _apt user; let it.
chmod 755 "$tmp"

if [ "$mode" = deb ]; then
	asset="toolwright_${version}_${arch}.deb"
else
	asset="toolwright_${version}_linux_${arch}.tar.gz"
fi

say "downloading $asset ($tag)"
fetch "$base_url/$tag/checksums.txt" "$tmp/checksums.txt" || die "could not download checksums.txt for $tag"
fetch "$base_url/$tag/$asset" "$tmp/$asset" || die "could not download $asset (is $tag published?)"

want="$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1; exit }' "$tmp/checksums.txt")"
[ -n "$want" ] || die "$asset is not listed in checksums.txt"
got="$(sha256sum "$tmp/$asset" | cut -d' ' -f1)"
[ "$want" = "$got" ] || die "checksum mismatch for $asset (expected $want, got $got): not installing"
say "checksum ok"

# --- install ----------------------------------------------------------------

if [ "$mode" = deb ]; then
	as_root env DEBIAN_FRONTEND=noninteractive apt-get install -y "$tmp/$asset"
	say "installed $tag: run 'tw' (or 'toolwright')"
	# A tw earlier on PATH (e.g. /usr/local/bin/tw) would shadow ours.
	first="$(command -v tw 2>/dev/null || true)"
	if [ -n "$first" ] && [ "$first" != /usr/bin/tw ]; then
		say "note: 'tw' on your PATH is $first, not toolwright's; use 'toolwright' or remove it"
	fi
	exit 0
fi

tar -xzf "$tmp/$asset" -C "$tmp" tw || die "$asset has no tw binary"
as_root install -d "$install_dir"
as_root install -m 0755 "$tmp/tw" "$install_dir/toolwright"
say "/usr/bin/tw belongs to ${owner:-no package (a file installed by hand)}, so it was left alone"
say "installed $tag as $install_dir/toolwright only: run 'toolwright' instead of 'tw'"
case ":$PATH:" in
*":$install_dir:"*) ;;
*) say "note: $install_dir is not on your PATH" ;;
esac

}

main "$@"
