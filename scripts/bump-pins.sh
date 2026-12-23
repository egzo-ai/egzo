#!/usr/bin/env bash
# The versions pinned where Dependabot cannot see them (.github/dependabot.yml does the rest), and where their releases come from:
# ARG lines of the Dockerfiles, NAME=version lines of the scripts (a trailing comment stays), and image digests in the
# workflows' run: lines, found by the image reference wherever it is in the file.
# It does not edit the docs: scripts/check-doc-pins.sh fails a bump until the docs that state the version follow it.
# Without arguments it prints which are behind; with --pr it opens, or updates, one pull request per pin on a branch
# bump/<pin>, from origin/main. .github/workflows/bump.yml runs it weekly with --pr.
#
# A release is only taken once its pin's cooldown is over (COOLDOWN_DAYS, 3 by default), so one that is pulled soon after it is
# published (a hijacked package) is not proposed. The harness TUIs have no cooldown: they take the newest release. A version that
# does not look like one (digits and dots, after a "v" the pin already has) or a digest that does not look like one is never written
# into a file.
#
# Node is pinned with the hashes of its two builds (harness/base checks the download against them): a Node bump writes all three,
# from SHASUMS256.txt once its signature checks against the Node release team's active keys (nodejs/release-keys). sysbox is the
# same, with the SHA-256 digests GitHub publishes for the release's two packages, and Kata with the one of its static amd64 archive.
#
# Deliberately not monitored (each is a decision, or not a dependency of what ships):
# - The images the specs build as fixtures (specs/**, docker.io/library/alpine:3 and the like, left on a moving tag so the specs
#   test what users pull); specs/fixtures/sshd is in Dependabot's docker list, the rest are written inline in the specs.
# - specs/requirements.txt: unpinned, so every CI run installs the newest release; there is nothing to bump.
# - The node:22-alpine of the Makefile's hub-web fallback (only used on a machine without npm; the CI has npm).
# - The runners' labels (ubuntu-26.04 and the like) and actions/setup-python's python-version: a move is a decision.
# - The web app's TypeScript major: 7 is the native compiler and svelte-check 4.x accepts only `^5 || ^6`, so
#   .github/dependabot.yml ignores the major. Remove that ignore when svelte-check supports 7 normally.
# - The opencode-ahp fork commit OpenCode is built from: it moves with the fork's own work, by hand.
set -euo pipefail

COOLDOWN_DAYS=${COOLDOWN_DAYS:-3}
now=$(date +%s)

# NAME | files | source | what it is (for the commit and the pull request) | cooldown in days (optional, COOLDOWN_DAYS by default;
# 0 is no cooldown). NAME is the ARG or variable, or for a digest: source, the name of its branch. Edits apply to every file; the
# pinned value is read from the first.
PINS='
CLAUDE_CODE_VERSION|harness/claude-code/Dockerfile|npm:@anthropic-ai/claude-code|Claude Code|0
OPENCODE_VERSION|harness/opencode/Dockerfile|npm:@opencode/cli|OpenCode|0
CODEX_VERSION|harness/codex/Dockerfile|npm:@openai/codex|Codex|0
PI_VERSION|harness/pi/Dockerfile|npm:@earendil-works/pi-coding-agent|pi|0
PLAYWRIGHT_MCP_VERSION|harness/base/Dockerfile|npm:@playwright/mcp|Playwright MCP (and its Chromium)
NODE_VERSION|harness/base/Dockerfile|node|Node
GO_VERSION|Dockerfile hub/Dockerfile go.mod hub/go.mod tools/go.mod|go|Go
GVISOR_VERSION|scripts/ci-engine.sh|gvisor|gVisor (the docker-gvisor platform of the CI)
SYSBOX_VERSION|scripts/ci-engine.sh|sysbox|sysbox (the docker-sysbox platform of the CI)
KATA_VERSION|scripts/ci-engine.sh|kata|Kata Containers (the docker-kata platform of the CI)
SPEC_REGISTRY|.github/workflows/specs.yml|digest:registry:2|The test registry of the specs (registry:2)
'

# The newest stable version of an npm package published before the cutoff.
latest_npm() {
	curl -fsSL "https://registry.npmjs.org/$1" | jq -r --argjson cutoff "$cutoff" '
		.time | to_entries[]
		| select(.key | test("^[0-9]+\\.[0-9]+\\.[0-9]+$"))
		| select(.value | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601 <= $cutoff)
		| .key' | sort -V | tail -1
}

# The newest LTS release of the Node major pinned in harness/base released before the cutoff: a new major is a decision, not a bump.
latest_node() {
	local major
	major=$(current NODE_VERSION node harness/base/Dockerfile | cut -d. -f1)
	curl -fsSL https://nodejs.org/dist/index.json | jq -r --argjson cutoff "$cutoff" --arg major "v$major." '
		.[] | select(.lts != false and (.version | startswith($major)))
		| select(.date + "T00:00:00Z" | fromdateiso8601 <= $cutoff)
		| .version | ltrimstr("v")' | sort -V | tail -1
}

# The SHA-256 of Node <version>'s Linux build for <arch> (x64, arm64), from its signed checksums.
node_sha256() {
	local work
	work=$(mktemp -d)
	curl -fsSL -o "$work/SHASUMS256.txt.asc" "https://nodejs.org/dist/v$1/SHASUMS256.txt.asc"
	curl -fsSL -o "$work/keys.kbx" https://github.com/nodejs/release-keys/raw/HEAD/gpg-only-active-keys/pubring.kbx
	gpgv --keyring "$work/keys.kbx" "$work/SHASUMS256.txt.asc" 2>/dev/null || { echo "Node $1: SHASUMS256.txt is not signed by a release key" >&2; rm -rf "$work"; return 1; }
	gpg --batch --quiet --no-default-keyring --keyring "$work/keys.kbx" --decrypt "$work/SHASUMS256.txt.asc" 2>/dev/null \
		| awk -v f="node-v$1-linux-$2.tar.xz" '$2 == f && $1 ~ /^[0-9a-f]{64}$/ {print $1}'
	rm -rf "$work"
}

# The newest stable Go that has a golang:<version>-alpine image (what the Dockerfiles build with). Go releases come from the Go
# team's own infrastructure and the image tags are rebuilt often, so there is no cooldown here.
latest_go() {
	for version in $(curl -fsSL 'https://go.dev/dl/?mode=json' | jq -r '.[].version | ltrimstr("go")' | sort -rV); do
		if curl -fsS -o /dev/null "https://hub.docker.com/v2/repositories/library/golang/tags/$version-alpine"; then
			echo "$version"
			return
		fi
	done
}

# The newest gVisor release published before the cutoff, as its archive is named (release-20261123.0 is 20261123.0), and only if
# the archive of both architectures is in gVisor's bucket, where scripts/ci-engine.sh takes it from.
latest_gvisor() {
	local version arch
	version=$(gh api 'repos/google/gvisor/releases?per_page=30' | jq -r --argjson cutoff "$cutoff" '
		.[] | select(.draft == false and .prerelease == false)
		| select(.published_at | fromdateiso8601 <= $cutoff)
		| .tag_name | select(test("^release-[0-9]+\\.[0-9]+$")) | ltrimstr("release-")' | sort -V | tail -1)
	for arch in x86_64 aarch64; do
		curl -fsS -o /dev/null "https://storage.googleapis.com/gvisor/releases/release/$version/$arch/gvisor.tar.bz2.sha512" || return 1
	done
	echo "$version"
}

# The newest stable release of a GitHub repository published before the cutoff, without a "v" prefix.
latest_github() {
	gh api "repos/$1/releases?per_page=30" | jq -r --argjson cutoff "$cutoff" '
		.[] | select(.draft == false and .prerelease == false)
		| select(.published_at | fromdateiso8601 <= $cutoff)
		| .tag_name | ltrimstr("v") | select(test("^[0-9]+\\.[0-9]+\\.[0-9]+$"))' | sort -V | tail -1
}

# The newest sysbox release published before the cutoff whose two packages have a digest on GitHub.
latest_sysbox() {
	local version
	version=$(latest_github nestybox/sysbox)
	[ -n "$(sysbox_sha256 "$version" amd64)" ] && [ -n "$(sysbox_sha256 "$version" arm64)" ] && echo "$version"
}

# The SHA-256 GitHub publishes for sysbox <version>'s package for <arch> (amd64, arm64).
sysbox_sha256() {
	gh api "repos/nestybox/sysbox/releases/tags/v$1" | jq -r --arg name "sysbox-ce_$1.linux_$2.deb" '
		.assets[] | select(.name == $name) | .digest // "" | ltrimstr("sha256:") | select(test("^[0-9a-f]{64}$"))'
}

# The newest Kata release published before the cutoff whose static amd64 archive has a digest on GitHub.
latest_kata() {
	local version
	version=$(latest_github kata-containers/kata-containers)
	[ -n "$(kata_sha256 "$version")" ] && echo "$version"
}

# The SHA-256 GitHub publishes for Kata <version>'s static amd64 archive.
kata_sha256() {
	gh api "repos/kata-containers/kata-containers/releases/tags/$1" | jq -r --arg name "kata-static-$1-amd64.tar.zst" '
		.assets[] | select(.name == $name) | .digest // "" | ltrimstr("sha256:") | select(test("^[0-9a-f]{64}$"))'
}

# The digest a Docker Hub image tag (registry:2, library images only) points to now. As for Go, the official images are rebuilt by
# Docker's own infrastructure, so there is no cooldown here.
latest_digest() {
	curl -fsSL "https://hub.docker.com/v2/repositories/library/${1%%:*}/tags/${1#*:}" | jq -r .digest
}

latest() {
	case "$1" in
	npm:*) latest_npm "${1#npm:}" ;;
	node) latest_node ;;
	go) latest_go ;;
	gvisor) latest_gvisor ;;
	sysbox) latest_sysbox ;;
	kata) latest_kata ;;
	digest:*) latest_digest "${1#digest:}" ;;
	esac
}

# What <file> pins now for a row (<name> <source>): the value of NAME= (up to a space or a comment), or for a digest the digest
# after the image reference, wherever that is in the file.
current() {
	case "$2" in
	digest:*) grep -oE "$(regex "${2#digest:}")@sha256:[0-9a-f]{64}" "$3" | head -1 | sed 's/.*@//' ;;
	*) sed -nE "s/^(ARG )?$1=([^[:space:]#]*).*/\\2/p" "$3" | head -1 ;;
	esac
}

regex() { printf '%s' "$1" | sed 's/[.[\*^$/]/\\&/g'; }

pr=false
[ "${1:-}" = --pr ] && pr=true
if $pr; then
	git fetch -q origin main '+refs/heads/bump/*:refs/remotes/origin/bump/*'
fi

status=0
while IFS='|' read -r arg files source label pin_cooldown; do
	[ -n "$arg" ] || continue
	cooldown=${pin_cooldown:-$COOLDOWN_DAYS}
	if ! [[ "$cooldown" =~ ^[0-9]+$ ]]; then
		echo "$arg: cooldown '$cooldown' is not a number of days" >&2
		status=1
		continue
	fi
	cutoff=$(( now - cooldown * 86400 ))
	read -r -a paths <<<"$files"
	have=$(current "$arg" "$source" "${paths[0]}")
	want=$(latest "$source" || true)
	if [[ "$source" = digest:* ]]; then
		image=${source#digest:}
		if ! [[ "$have" =~ ^sha256:[0-9a-f]{64}$ && "$want" =~ ^sha256:[0-9a-f]{64}$ ]]; then
			echo "$arg: no usable digest of $image in ${paths[0]} or from Docker Hub (have '$have', got '$want')" >&2
			status=1
			continue
		fi
		if [ "$have" = "$want" ]; then
			echo "$arg $image@$have: current"
			continue
		fi
		edits=("s|$(regex "$image")@sha256:[0-9a-f]{64}|$image@$want|g")
	else
		# A pin written with a "v" (v2.46.1) keeps it; the versions compare without it.
		prefix=
		[[ "$have" = v* ]] && prefix=v
		have=${have#v}
		if ! [[ "$want" =~ ^[0-9]+(\.[0-9]+)+$ ]]; then
			echo "$arg: no usable version from $source (got '$want')" >&2
			status=1
			continue
		fi
		if [ "$have" = "$want" ] || [ "$(printf '%s\n%s\n' "$have" "$want" | sort -V | tail -1)" = "$have" ]; then
			echo "$arg $have: current"
			continue
		fi
		edits=("s/^(ARG )?$arg=[^[:space:]#]*/\\1$arg=$prefix$want/")
		want=$prefix$want
		have=$prefix$have
	fi
	echo "$arg $have -> $want"
	$pr || continue

	branch=bump/$(echo "$arg" | tr 'A-Z_' 'a-z-')
	if git rev-parse -q --verify "origin/$branch" >/dev/null &&
		[ "$(current "$arg" "$source" <(git show "origin/$branch:${paths[0]}"))" = "$want" ]; then
		echo "  $branch already proposes $want"
		continue
	fi
	if [ "$source" = node ]; then
		amd64=$(node_sha256 "$want" x64) && arm64=$(node_sha256 "$want" arm64) && [ -n "$amd64" ] && [ -n "$arm64" ] || {
			echo "  Node $want: no verified hashes, not proposed" >&2
			status=1
			continue
		}
		edits+=("s/^ARG NODE_SHA256_AMD64=.*/ARG NODE_SHA256_AMD64=$amd64/" "s/^ARG NODE_SHA256_ARM64=.*/ARG NODE_SHA256_ARM64=$arm64/")
	fi
	if [ "$source" = sysbox ]; then
		amd64=$(sysbox_sha256 "$want" amd64) && arm64=$(sysbox_sha256 "$want" arm64) && [ -n "$amd64" ] && [ -n "$arm64" ] || {
			echo "  sysbox $want: no published digests, not proposed" >&2
			status=1
			continue
		}
		edits+=("s/^SYSBOX_SHA256_AMD64=.*/SYSBOX_SHA256_AMD64=$amd64/" "s/^SYSBOX_SHA256_ARM64=.*/SYSBOX_SHA256_ARM64=$arm64/")
	fi
	if [ "$source" = kata ]; then
		amd64=$(kata_sha256 "$want") && [ -n "$amd64" ] || {
			echo "  Kata $want: no published digest, not proposed" >&2
			status=1
			continue
		}
		edits+=("s/^KATA_SHA256_AMD64=.*/KATA_SHA256_AMD64=$amd64/")
	fi
	# The CI's setup-go takes its Go from the go directive of go.mod, so the modules move with the images: a Go security release
	# would otherwise still fail govulncheck in the CI after the images took it.
	[ "$source" = go ] && edits+=("s/^go [0-9.]*$/go $want/")
	git switch -q -C "$branch" origin/main
	for edit in "${edits[@]}"; do sed -i -E "$edit" "${paths[@]}"; done
	title="$label ${want#sha256:}"
	[[ "$source" = digest:* ]] && title="$label: digest ${want:7:12}"
	git commit -q -m "$title" -m "Bumped by scripts/bump-pins.sh: $arg from $have to $want." -- "${paths[@]}"
	git push -q -f origin "$branch"
	if [ "$cooldown" = 0 ]; then
		delay="no cooldown"
	else
		delay="at least $cooldown days after its release"
	fi
	body="\`$arg\` from $have to $want (\`${files}\`), $delay.

Opened by \`.github/workflows/bump.yml\`. The specs build the real images with it; merge when they pass, and it ships with the next release."
	# The docs are not edited here: scripts/check-doc-pins.sh fails the pull request until the ones that state the version are, and
	# the notes found on the old release are for a person to test again or leave. List where the old version is named.
	if [[ "$source" != digest:* ]]; then
		named=$(git grep -nwF -e "${have#v}" -- docs README.md DESIGN.md || true)
		[ -z "$named" ] || body="$body

Docs that name $have (\`scripts/check-doc-pins.sh\` fails until the ones stating the tested or needed version are updated; notes found on $have stay unless tested again):

\`\`\`
$named
\`\`\`"
	fi
	if [ "$(gh pr view "$branch" --json state -q .state 2>/dev/null || true)" = OPEN ]; then
		gh pr edit "$branch" --title "$title" --body "$body" >/dev/null
		echo "  updated the pull request of $branch"
	else
		gh pr create --base main --head "$branch" --title "$title" --body "$body"
	fi
done <<<"$PINS"
$pr && git switch -q --detach origin/main
exit $status
