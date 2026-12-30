#!/usr/bin/env bash
# The commit whose push run of specs.yml on main stands for a commit: the commit itself, or, when it has no run, the nearest one
# before it that has one, as long as only paths that specs.yml ignores (paths-ignore: docs, the website) changed in between.
# It prints that commit, and fails when there is none. The release gate (release.yml) uses it.
#
# Usage: specs-commit.sh <commit>   (in a clone with main's history; GH_TOKEN and GH_REPO set, needs actions: read)
set -euo pipefail

commit=$(git rev-parse --verify "$1^{commit}")
workflow=.github/workflows/specs.yml

# specs.yml is the one list of the ignored paths. Its two events must agree: what a pull request skipped, main skips.
lists=$(git show "$commit:$workflow" | sed -nE 's/^ +paths-ignore: \[(.*)\]$/\1/p')
if [ "$(wc -l <<< "$lists")" != 2 ] || [ "$(sort -u <<< "$lists" | wc -l)" != 1 ]; then
  echo "$workflow: expected the same one-line paths-ignore: [...] under pull_request and push" >&2
  exit 1
fi
ignored=()
while read -r path; do ignored+=(":(top,exclude,glob)$path"); done < <(head -1 <<< "$lists" | tr -d "' " | tr ',' '\n')

for candidate in $(git rev-list --first-parent --max-count=100 "$commit"); do
  changed=$(git diff --name-only --no-renames "$candidate" "$commit" -- ':(top)' "${ignored[@]}")
  if [ -n "$changed" ]; then
    echo "no run of specs on main for $commit, nor for a commit before it that differs only in docs or the website. Changed since $candidate:" >&2
    head -5 <<< "$changed" >&2
    exit 1
  fi
  runs=$(gh api "repos/$GH_REPO/actions/workflows/specs.yml/runs?head_sha=$candidate&event=push&branch=main" --jq .total_count)
  if [ "$runs" != 0 ]; then
    echo "$candidate"
    exit 0
  fi
done
echo "no run of specs on main for $commit or the 100 commits before it" >&2
exit 1
