#!/bin/sh
# Installs the egzo CLI: https://github.com/egzo-ai/egzo
#
#   curl -fsSL https://github.com/egzo-ai/egzo/releases/latest/download/install.sh | sh
#
# It downloads the release binary for this machine (Linux, amd64 or arm64), checks it against the release's SHA256SUMS and
# installs it as `egzo` in ~/.local/bin (/usr/local/bin when run as root), with no sudo. Running it again upgrades in place.
#
#   EGZO_VERSION       the release to install, e.g. 0.16.0 (default: the latest release)
#   EGZO_INSTALL_DIR   where to put egzo (default: ~/.local/bin, or /usr/local/bin for root)
#   EGZO_RELEASES_URL  where the releases are (default: https://github.com/egzo-ai/egzo/releases), for a mirror
#
# Everything is in main, called on the last line, so a download cut off halfway runs nothing.

set -eu

say() {
	printf 'egzo-install: %s\n' "$*" >&2
}

fail() {
	say "error: $*"
	exit 1
}

# download URL FILE: with curl, or wget when there is no curl.
download() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --proto '=https,file' --retry 3 -o "$2" "$1" || fail "could not download $1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1" || fail "could not download $1"
	else
		fail "neither curl nor wget is installed"
	fi
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d' ' -f1
	else
		fail "neither sha256sum nor shasum is installed: cannot check the download"
	fi
}

main() {
	releases=${EGZO_RELEASES_URL:-https://github.com/egzo-ai/egzo/releases}
	version=${EGZO_VERSION:-latest}
	version=${version#v}

	os=$(uname -s)
	case "$os" in
	Linux) os=linux ;;
	*) fail "there is no egzo build for $os yet; egzo runs on Linux (see https://github.com/egzo-ai/egzo/blob/main/docs/install.md)" ;;
	esac
	machine=$(uname -m)
	case "$machine" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) fail "there is no egzo build for $machine; there are builds for amd64 (x86_64) and arm64 (aarch64)" ;;
	esac
	asset="egzo-$os-$arch"

	if [ -n "${EGZO_INSTALL_DIR:-}" ]; then
		dir=$EGZO_INSTALL_DIR
	elif [ "$(id -u)" = 0 ]; then
		dir=/usr/local/bin
	else
		[ -n "${HOME:-}" ] || fail "HOME is not set; set EGZO_INSTALL_DIR"
		dir=$HOME/.local/bin
	fi

	if [ "$version" = latest ]; then
		base="$releases/latest/download"
	else
		base="$releases/download/$version"
	fi

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' HUP INT TERM

	say "downloading $asset ($version)"
	download "$base/$asset" "$tmp/$asset"
	download "$base/SHA256SUMS" "$tmp/SHA256SUMS"

	# A line is "<sha256>  <file>", or "<sha256> *<file>" when written in binary mode.
	want=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1; exit }' "$tmp/SHA256SUMS")
	[ -n "$want" ] || fail "$asset is not listed in the release's SHA256SUMS"
	got=$(sha256 "$tmp/$asset")
	[ "$got" = "$want" ] || fail "checksum mismatch for $asset: expected $want, got $got; nothing was installed"
	say "checksum ok"

	mkdir -p "$dir" 2>/dev/null || fail "cannot create $dir; set EGZO_INSTALL_DIR to a directory you can write to"
	[ -w "$dir" ] || fail "cannot write to $dir; set EGZO_INSTALL_DIR to a directory you can write to, or run as root"
	# Copied next to the target, then renamed over it: an egzo that is running keeps its old file, and a full disk leaves the old
	# egzo in place.
	cp "$tmp/$asset" "$dir/.egzo.new.$$" || { rm -f "$dir/.egzo.new.$$"; fail "cannot write to $dir"; }
	chmod 0755 "$dir/.egzo.new.$$"
	mv -f "$dir/.egzo.new.$$" "$dir/egzo"
	say "installed $dir/egzo"

	if installed=$("$dir/egzo" version 2>/dev/null); then
		say "$installed"
	else
		say "warning: $dir/egzo does not run on this machine"
	fi

	case ":${PATH:-}:" in
	*":$dir:"*) cmd=egzo ;;
	*)
		cmd="$dir/egzo"
		say "warning: $dir is not on your PATH; add it, for example in ~/.profile:"
		say "  export PATH=\"$dir:\$PATH\""
		;;
	esac

	say "next: check that your container engine is ready for egzo:"
	say "  $cmd system check"
	say "then see https://github.com/egzo-ai/egzo#quick-start"
}

main "$@"
