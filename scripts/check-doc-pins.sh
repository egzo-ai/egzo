#!/bin/sh
# The docs that state a version egzo pins must state the pinned one. scripts/bump-pins.sh moves a pin and not the docs, on purpose:
# a doc that says what is tested or needed should only say so once a person has looked at it again, the notes found on the older
# release included. So a bump's pull request fails here (make lint) until its docs are updated in the same pull request.
#
# Each row: file that pins | extended regex whose first group is the pinned version | doc | extended regex whose first group is the
# version the doc states | how much of the pin the doc states: full, minor (1.27 of 1.27.5) or major (2 of 2.6.4).
# Every row must match in both files, so a reworded doc fails too instead of silently no longer being checked: update its row.
# Notes that record what was seen on a given release ("Found on Kata 4.4.0") are history, not a claim, and a floor such as gVisor's
# "release-20261012 or later" stays true as the pin moves: neither has a row.
set -eu
cd "$(dirname "$0")/.."

ROWS='
scripts/ci-engine.sh|^KATA_VERSION=([0-9.]+)|docs/kata.md|tested on .*\(Kata ([0-9.]+)\)|full
scripts/ci-engine.sh|^KATA_VERSION=([0-9.]+)|docs/kata.md|kata-static-([0-9.]+)-amd64\.tar\.zst|full
go.mod|^go ([0-9.]+)$|docs/install.md|You need Go ([0-9.]+) or later|minor
harness/opencode/Dockerfile|^ARG OPENCODE_VERSION=([0-9.]+)|docs/harnesses.md|OpenCode ([0-9]+)[^0-9.]|major
harness/opencode/Dockerfile|^ARG OPENCODE_VERSION=([0-9.]+)|docs/sandboxing.md|OpenCode ([0-9]+)[^0-9.]|major
'

# The version <file> holds where <regex> matches (the first group), one per match.
extract() { sed -nE "s#.*$2.*#\\1#p" "$1"; }

status=0
while IFS='|' read -r pinfile pinregex doc docregex part; do
	[ -n "$pinfile" ] || continue
	pin=$(extract "$pinfile" "$pinregex" | head -1)
	if [ -z "$pin" ]; then
		echo "$pinfile: nothing matches /$pinregex/ (update the row in $0)" >&2
		status=1
		continue
	fi
	case "$part" in
	full) want=$pin ;;
	minor) want=$(echo "$pin" | cut -d. -f1-2) ;;
	major) want=$(echo "$pin" | cut -d. -f1) ;;
	*) echo "$0: unknown part '$part'" >&2; exit 2 ;;
	esac
	stated=$(extract "$doc" "$docregex")
	if [ -z "$stated" ]; then
		echo "$doc: nothing matches /$docregex/ (the doc was reworded? update the row in $0)" >&2
		status=1
		continue
	fi
	for version in $stated; do
		if [ "$version" != "$want" ]; then
			echo "$doc: states $version where $pinfile pins $pin (/$docregex/)" >&2
			status=1
		fi
	done
done <<EOF
$ROWS
EOF
[ "$status" = 0 ] && echo "the docs state the pinned versions"
exit $status
