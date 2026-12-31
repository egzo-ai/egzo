#!/bin/sh
# Stops what setup.sh started: the demo project (its containers) and the hub. The hub's database and the project's
# volumes stay, so running setup.sh again keeps the same project, roles and history. With --everything, they go too:
# the next setup.sh is a first start, with a new project and a new admin password.
set -eu
KIT=$(cd "$(dirname "$0")" && pwd)
PORT=${PORT:-8080}
DEMO=${DEMO:-/tmp/egzo-sandbox/demo}
EGZO=${EGZO:-$(command -v egzo || true)}
EVERYTHING=${1:-}

say() { echo "egzo-sandbox: $*"; }

if [ -d "$DEMO" ] && [ -f "$DEMO/egzo.yaml" ]; then
	say "taking the demo project down"
	# The link must reach the hub directly: the CLI hands the link HTTPS_PROXY, and a proxy cannot reach the gateway.
	( cd "$DEMO" && env -u HTTP_PROXY -u HTTPS_PROXY -u http_proxy -u https_proxy \
		NO_PROXY=localhost,127.0.0.1,::1,172.17.0.1 "$EGZO" project down --force ) || true
fi

if ( cd "$KIT" && docker compose ps -q hub 2>/dev/null | grep -q . ); then
	say "stopping the hub (compose)"
	if [ "$EVERYTHING" = "--everything" ]; then
		( cd "$KIT" && docker compose down -v ) || true
	else
		( cd "$KIT" && docker compose down ) || true
	fi
elif pid=$(pgrep -f 'bin/egzo-hub$'); then
	say "stopping the hub ($pid)"
	kill "$pid"
fi

if [ "$EVERYTHING" = "--everything" ]; then
	say "removing the hub's database and the demo project's volumes"
	rm -rf "${DATA:-/tmp/egzo-sandbox}"
	for v in $(docker volume ls -q --filter label=ai.egzo.project="$(basename "$DEMO")"); do
		docker volume rm "$v" >/dev/null 2>&1 || true
	done
	rm -rf "$DEMO"
fi
say "done"
