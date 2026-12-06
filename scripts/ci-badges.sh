#!/usr/bin/env bash
# The README's badges of the specs per platform: one shields.io endpoint file per cell of specs.yml, on the `badges` branch.
#
# GitHub's own badge is per workflow, and a failing experimental cell does not fail the specs run (continue-on-error), so
# it would show "passing" over a red cell. This reads the conclusion of each `specs (<cell>)` job of a run from the API and
# writes badges/specs-<cell>.json ({"schemaVersion":1,...}), which the README shows through img.shields.io/endpoint. A cell run as
# shards, `specs (<cell>, <shard>)`, has one badge: failing when a shard failed, passing when every shard passed.
#
# Usage: ci-badges.sh <run id> <run attempt>   (GH_TOKEN, GITHUB_REPOSITORY set; needs actions: read, contents: write)
# A run older than the one that last wrote the badges leaves them alone, as does a cell that was cancelled or skipped.
set -euo pipefail

run_id=$1
attempt=$2
repo=${GITHUB_REPOSITORY:?}
branch=badges

created=$(gh api "repos/$repo/actions/runs/$run_id" --jq .created_at)
jobs=$(gh api --paginate "repos/$repo/actions/runs/$run_id/attempts/$attempt/jobs" \
  --jq '.jobs[] | select(.name | startswith("specs (")) | [(.name | ltrimstr("specs (") | rtrimstr(")")), .conclusion // ""] | @tsv')

work=$(mktemp -d)
cd "$work"
git init -q
git remote add origin "https://github.com/$repo"
auth="AUTHORIZATION: basic $(printf 'x-access-token:%s' "$GH_TOKEN" | base64 -w0)"
git config http.https://github.com/.extraheader "$auth"
git config user.name 'github-actions[bot]'
git config user.email '41898282+github-actions[bot]@users.noreply.github.com'
if git fetch -q --depth 1 origin "$branch"; then
  git checkout -q -b "$branch" FETCH_HEAD
else
  git checkout -q --orphan "$branch"
fi

# ISO 8601 times in UTC compare as strings.
if [ -f last-run ] && [[ "$created" < "$(cat last-run)" ]]; then
  echo "run $run_id ($created) is older than the one the badges show ($(cat last-run)); leaving them"
  exit 0
fi

# One conclusion per cell: a failed shard fails it; a shard neither passed nor failed (cancelled, skipped) leaves it as it was.
declare -A cells=()
while IFS=$'\t' read -r job conclusion; do
  [ -n "$job" ] || continue
  cell=${job%%, *}
  case "$conclusion" in
    failure | timed_out) cells[$cell]=failure ;;
    success) [ -n "${cells[$cell]:-}" ] || cells[$cell]=success ;;
    *) [ "${cells[$cell]:-}" = failure ] || cells[$cell]=$conclusion ;;
  esac
done <<<"$jobs"

changed=false
for cell in "${!cells[@]}"; do
  conclusion=${cells[$cell]}
  case "$conclusion" in
    success) message=passing color=brightgreen ;;
    failure | timed_out) message=failing color=red ;;
    *) echo "specs ($cell): $conclusion, badge left as it was"; continue ;;
  esac
  jq -n --arg label "$cell" --arg message "$message" --arg color "$color" \
    '{schemaVersion: 1, label: $label, message: $message, color: $color}' >"specs-$cell.json"
  echo "specs ($cell): $message"
  changed=true
done

$changed || exit 0
echo "$created" >last-run
git add -A
if git diff --cached --quiet; then
  echo "badges unchanged"
  exit 0
fi
git commit -q -m "Specs badges of run $run_id"
git push -q origin "HEAD:$branch"
