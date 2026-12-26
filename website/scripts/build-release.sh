#!/bin/sh
# What is published: the site of this checkout with the docs of the latest release, never this checkout's docs.
# A release that is a draft or a pre-release (a tag with a "-") does not count. EGZO_RELEASE overrides the tag.
set -eu
cd "$(dirname "$0")/.."

repo=https://github.com/egzo-ai/egzo
# releases/latest redirects to releases/tag/<tag>
tag=${EGZO_RELEASE:-$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$repo/releases/latest" | sed -n 's#.*/releases/tag/##p')}
[ -n "$tag" ] || { echo "no latest release found at $repo" >&2; exit 1; }
echo "docs of egzo $tag"

rm -rf .release
git -c advice.detachedHead=false clone -q --depth 1 --branch "$tag" "$repo.git" .release
EGZO_DOCS_ROOT=.release EGZO_DOCS_REF=$tag npm run build
