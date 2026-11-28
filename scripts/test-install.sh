#!/bin/sh
# Tests install.sh against a real published release, in throwaway containers (needs docker and the network).
#
#   scripts/test-install.sh [version]     # default 0.16.0, the first release the tests were written against
#
# Each case runs the installer as people do (piped to sh) in a fresh container: with curl as a user, with only busybox wget as
# root, a re-run that upgrades, an arm64 machine, a machine with no build, and a release whose checksum does not match.
# The cases are scripts that run in the container, single-quoted on purpose.
# shellcheck disable=SC2016
set -eu

version=${1:-0.16.0}
root=$(cd "$(dirname "$0")/.." && pwd)
curl_image=curlimages/curl:8.17.0
alpine_image=alpine:3.22
failed=0

# run NAME IMAGE USER SCRIPT: SCRIPT runs in sh with /install.sh, EGZO_VERSION and $want_amd64/$want_arm64 (the checksums).
run() {
	name=$1 image=$2 user=$3 script=$4
	if out=$(docker run --rm -i --user "$user" --network bridge \
		-e EGZO_VERSION="$version" -e want_amd64="$want_amd64" -e want_arm64="$want_arm64" \
		-v "$root/install.sh:/install.sh:ro" --entrypoint sh "$image" -euc "$script" 2>&1); then
		echo "ok    $name"
	else
		echo "FAIL  $name"
		echo "$out" | sed 's/^/      /'
		failed=1
	fi
}

sums=$(curl -fsSL "https://github.com/egzo-ai/egzo/releases/download/$version/SHA256SUMS")
want_amd64=$(echo "$sums" | awk '$2 == "egzo-linux-amd64" { print $1 }')
want_arm64=$(echo "$sums" | awk '$2 == "egzo-linux-arm64" { print $1 }')
[ -n "$want_amd64" ] && [ -n "$want_arm64" ] || { echo "no checksums for $version" >&2; exit 1; }

run "curl, as a user: ~/.local/bin, checksum, version, PATH warning, next step" "$curl_image" 1000:1000 '
	export HOME=/tmp/home
	out=$(sh < /install.sh 2>&1); echo "$out"
	[ "$(sha256sum "$HOME/.local/bin/egzo" | cut -d" " -f1)" = "$want_amd64" ]
	echo "$out" | grep -q "checksum ok"
	echo "$out" | grep -q "egzo $EGZO_VERSION"
	echo "$out" | grep -q "/tmp/home/.local/bin is not on your PATH"
	echo "$out" | grep -q "/tmp/home/.local/bin/egzo system check"
	[ -z "$(ls -A /tmp | grep -v "^home$")" ]   # the download directory is gone'

run "re-run upgrades in place, on PATH: no warning" "$curl_image" 1000:1000 '
	export HOME=/tmp/home PATH="/tmp/home/.local/bin:$PATH"
	mkdir -p "$HOME/.local/bin" && echo old > "$HOME/.local/bin/egzo"
	out=$(sh < /install.sh 2>&1); echo "$out"
	[ "$(sha256sum "$HOME/.local/bin/egzo" | cut -d" " -f1)" = "$want_amd64" ]
	if echo "$out" | grep -q "not on your PATH"; then exit 1; fi
	echo "$out" | grep -q "^egzo-install:   egzo system check"
	[ "$(ls -A "$HOME/.local/bin")" = egzo ]'

run "busybox wget only, as root: /usr/local/bin" "$alpine_image" 0:0 '
	if command -v curl; then exit 1; fi
	sh < /install.sh
	[ "$(sha256sum /usr/local/bin/egzo | cut -d" " -f1)" = "$want_amd64" ]
	egzo version | grep -q "$EGZO_VERSION"'

run "EGZO_INSTALL_DIR, and a v in EGZO_VERSION" "$curl_image" 1000:1000 '
	EGZO_INSTALL_DIR=/tmp/bin EGZO_VERSION=v$EGZO_VERSION sh < /install.sh
	[ "$(sha256sum /tmp/bin/egzo | cut -d" " -f1)" = "$want_amd64" ]'

run "the latest release, with no EGZO_VERSION" "$curl_image" 1000:1000 '
	unset EGZO_VERSION; export HOME=/tmp/home
	sh < /install.sh
	"$HOME/.local/bin/egzo" version'

run "arm64 (aarch64) gets the arm64 binary" "$curl_image" 1000:1000 '
	mkdir /tmp/fake && printf "#!/bin/sh\ncase \"\$1\" in -m) echo aarch64 ;; *) echo Linux ;; esac\n" > /tmp/fake/uname
	chmod +x /tmp/fake/uname; export PATH="/tmp/fake:$PATH" HOME=/tmp/home
	out=$(sh < /install.sh 2>&1); echo "$out"
	[ "$(sha256sum "$HOME/.local/bin/egzo" | cut -d" " -f1)" = "$want_arm64" ]
	echo "$out" | grep -q "does not run on this machine"'

run "no build for macOS or i686: a clear error, nothing installed" "$curl_image" 1000:1000 '
	export HOME=/tmp/home
	mkdir /tmp/fake && printf "#!/bin/sh\necho Darwin\n" > /tmp/fake/uname && chmod +x /tmp/fake/uname
	if out=$(PATH="/tmp/fake:$PATH" sh < /install.sh 2>&1); then echo "$out"; echo "expected a failure"; exit 1; fi; echo "$out"
	echo "$out" | grep -q "no egzo build for Darwin"
	printf "#!/bin/sh\ncase \"\$1\" in -m) echo i686 ;; *) echo Linux ;; esac\n" > /tmp/fake/uname
	if out=$(PATH="/tmp/fake:$PATH" sh < /install.sh 2>&1); then echo "$out"; echo "expected a failure"; exit 1; fi; echo "$out"
	echo "$out" | grep -q "no egzo build for i686"
	[ ! -e "$HOME/.local/bin/egzo" ]'

run "a checksum mismatch installs nothing, and keeps the old egzo" "$curl_image" 1000:1000 '
	export HOME=/tmp/home
	d=/tmp/mirror/download/$EGZO_VERSION && mkdir -p "$d" "$HOME/.local/bin"
	echo old > "$HOME/.local/bin/egzo"
	curl -fsSL -o "$d/SHA256SUMS" "https://github.com/egzo-ai/egzo/releases/download/$EGZO_VERSION/SHA256SUMS"
	echo "not egzo" > "$d/egzo-linux-amd64"
	if out=$(EGZO_RELEASES_URL=file:///tmp/mirror sh < /install.sh 2>&1); then echo "$out"; echo "expected a failure"; exit 1; fi; echo "$out"
	echo "$out" | grep -q "checksum mismatch for egzo-linux-amd64"
	[ "$(cat "$HOME/.local/bin/egzo")" = old ]
	sed -i /egzo-linux-amd64/d "$d/SHA256SUMS"
	if out=$(EGZO_RELEASES_URL=file:///tmp/mirror sh < /install.sh 2>&1); then echo "$out"; echo "expected a failure"; exit 1; fi; echo "$out"
	echo "$out" | grep -q "not listed in the release"'

run "a release that does not exist: a clear error" "$curl_image" 1000:1000 '
	export HOME=/tmp/home
	if out=$(EGZO_VERSION=0.0.0-nope sh < /install.sh 2>&1); then echo "$out"; echo "expected a failure"; exit 1; fi; echo "$out"
	echo "$out" | grep -q "could not download https://github.com/egzo-ai/egzo/releases/download/0.0.0-nope/egzo-linux-amd64"'

exit $failed
