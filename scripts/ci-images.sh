#!/bin/bash
# The images of one CI run, built once per architecture by the `images` jobs of specs.yml and handed to the jobs that use them
# as workflow artifacts: the specs run on the very images (and the very egzo binary) that the release pushes.
#
#   scripts/ci-images.sh save <version> <dir>      after `docker buildx bake` loaded them: <group>.tar.zst per group in <dir>, and
#                                                  <group>.images, the names it holds
#   scripts/ci-images.sh load <engine> <dir>       every <dir>/*.tar.zst into the engine of a specs platform (ci-engine.sh), each
#                                                  removed once loaded; then every name of <group>.images must be in the engine
#   scripts/ci-images.sh cli <dir>/egzo.tar.zst <file>   the egzo binary of the egzo image in that archive, to <file>
#
# The groups, so that a job downloads only what it uses and a layer that images share is saved once per group:
#   egzo      the egzo image (the sidecars)
#   hub       the hub image
#   harness   the harness base, every harness image and its Docker variant: they all share the base's layers
# The names are what docker-bake.hcl tags (`docker buildx bake --print`), ghcr.io/egzo-ai/<image>:<version>. A release build is
# pushed by digest and tagged without a version (PUSH_BY_DIGEST), which the engine loads as :latest: those are tagged <version>.
#
# The runners' Docker (29) uses the containerd image store (`docker info`: driver-type io.containerd.snapshotter.v1), so `docker save`
# writes an OCI layout with Docker's manifest.json beside it; Podman 5.7 loads it by manifest.json's names. `load` checks the names
# anyway: an engine that took the OCI annotations (org.opencontainers.image.ref.name is the tag alone) would fail there, naming the image.
set -euo pipefail
shopt -s nullglob

usage() {
	echo "usage: ci-images.sh save <version> <dir> | load <engine> <dir> | cli <archive> <file>" >&2
	exit 2
}

# The CLI of an engine of scripts/ci-engine.sh. The rootful Podman's storage is root's; the rootless one's is the runner user's.
engine_cli() {
	case "$1" in
	docker | docker-*) echo docker ;;
	podman) echo "sudo podman" ;;
	podman-rootless) echo podman ;;
	*) echo "unknown engine: $1" >&2; exit 2 ;;
	esac
}

case "${1:-}" in
save)
	[ $# -eq 3 ] || usage
	version=$2 dir=$3
	mkdir -p "$dir"
	for group in egzo hub harness; do
		case $group in
		egzo) filter='select(.key == "egzo")' ;;
		hub) filter='select(.key == "hub")' ;;
		harness) filter='select(.key | startswith("harness"))' ;;
		esac
		images=""
		for tag in $(docker buildx bake --print 2>/dev/null | jq -r ".target | to_entries[] | $filter | .value.tags[]"); do
			case ${tag##*/} in
			*:*) ;;
			*)
				docker tag "$tag:latest" "$tag:$version"
				docker rmi "$tag:latest" >/dev/null
				tag=$tag:$version
				;;
			esac
			images="$images $tag"
		done
		[ -n "$images" ] || { echo "no image in the group $group" >&2; exit 1; }
		echo "$group:$images"
		# shellcheck disable=SC2086
		docker save $images | zstd -q -T0 -3 -o "$dir/$group.tar.zst"
		zstd -q -t "$dir/$group.tar.zst"
		# an empty stream compresses to a few bytes; the smallest image here is megabytes
		[ "$(stat -c %s "$dir/$group.tar.zst")" -gt 65536 ] || { echo "$dir/$group.tar.zst is empty" >&2; exit 1; }
		# shellcheck disable=SC2086
		printf '%s\n' $images > "$dir/$group.images"
	done
	ls -l "$dir"
	;;
load)
	[ $# -eq 3 ] || usage
	cli=$(engine_cli "$2")
	found=0
	for archive in "$3"/*.tar.zst; do
		found=1
		echo "$archive"
		zstd -dc "$archive" | $cli load
		# Podman copies the stream to /var/tmp first: room for it
		rm "$archive"
	done
	[ "$found" = 1 ] || { echo "no image archive in $3" >&2; exit 1; }
	for list in "$3"/*.images; do
		while read -r image; do
			$cli image inspect "$image" >/dev/null 2>&1 || { echo "$2 has no image $image after loading $list" >&2; exit 1; }
			echo "loaded: $image"
		done < "$list"
	done
	;;
cli)
	# Read from the archive, not from an engine: the binary of another architecture (the release's) cannot run, nor always be
	# created as a container, here. The binary is the last layer of the egzo image (Dockerfile: COPY --from=build /egzo /egzo).
	[ $# -eq 3 ] || usage
	tmp=$(mktemp -d)
	zstd -dc "$2" | tar -x -C "$tmp"
	layer=$(jq -r '.[0].Layers[-1]' "$tmp/manifest.json")
	tar -x -C "$tmp" -f "$tmp/$layer" egzo
	install -m 0755 "$tmp/egzo" "$3"
	rm -rf "$tmp"
	file "$3" 2>/dev/null || true
	;;
*) usage ;;
esac
