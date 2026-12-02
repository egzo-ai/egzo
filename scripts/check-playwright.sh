#!/bin/sh
# hub/e2e's browser tests need the playwright package (hub/e2e/requirements.txt) at the version of Playwright's image they run in
# (hub/e2e/Dockerfile): the image ships the browsers that version drives. Dependabot moves both in one pull request
# (.github/dependabot.yml, the hub-e2e group); this fails if they ever differ.
set -eu
cd "$(dirname "$0")/../hub/e2e"
image=$(sed -nE 's|^FROM mcr\.microsoft\.com/playwright/python:v([0-9.]+)-.*|\1|p' Dockerfile)
package=$(sed -nE 's/^playwright==([0-9.]+).*/\1/p' requirements.txt)
if [ -z "$image" ] || [ -z "$package" ] || [ "$image" != "$package" ]; then
	echo "hub/e2e: the Playwright image is v${image:-?} and the playwright package ${package:-?}; they must be the same version" >&2
	exit 1
fi
echo "hub/e2e: Playwright image and package both at $image"
