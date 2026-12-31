#!/bin/sh
# Sets up the hub inside an agent sandbox: the demo harness image, the hub on :8080, and a demo project linked to it.
# It needs the agent to have Docker (Docker in Docker: sysbox or Kata, see README.md). Safe to run again: it only does
# what is missing.
#
#   ./setup.sh                                   # the hub image from compose.yaml
#   HUB_BINARY=/src/egzo/bin/egzo-hub ./setup.sh # a hub built from source, run as a process (what UI work wants)
#
# Everything can be moved: ADMIN_PASSWORD, PORT, DEMO (the demo project's directory), EGZO (the CLI), DATA (the
# hub's database), HUB_LOG.
set -eu
KIT=$(cd "$(dirname "$0")" && pwd)
PORT=${PORT:-8080}
ADMIN_PASSWORD=${ADMIN_PASSWORD:-}
DATA=${DATA:-/tmp/egzo-sandbox/hub-data}
HUB_LOG=${HUB_LOG:-/tmp/egzo-sandbox/hub.log}
DEMO=${DEMO:-/tmp/egzo-sandbox/demo}
EGZO=${EGZO:-$(command -v egzo || true)}
HUB_BINARY=${HUB_BINARY:-}
# What the demo project names in `hub:`: a link runs in a container, where localhost is the link itself.
LINK_URL=${LINK_URL:-http://172.17.0.1:$PORT}
# The OpenCode harness image the scripted agent is built on: it must be the same egzo as the CLI and the sidecars (see README).
HARNESS_IMAGE=${HARNESS_IMAGE:-ghcr.io/egzo-ai/egzo-harness-opencode:dev}
# The CLI must not hand the link the sandbox's own proxy: the link dials the hub directly, and a proxy cannot reach
# 172.17.0.1 (see README, "If the agent reaches the world through a proxy").
PROXY_UNSET="HTTP_PROXY HTTPS_PROXY http_proxy https_proxy ALL_PROXY all_proxy"

say() { echo "egzo-sandbox: $*"; }
die() { echo "egzo-sandbox: $*" >&2; exit 1; }

[ -n "$EGZO" ] || die "no egzo on PATH: install it, or set EGZO=/path/to/egzo"

# --- Docker ---------------------------------------------------------------------------------------------------------------
docker info >/dev/null 2>&1 || die "no Docker daemon in this sandbox: see README.md, 'What the sandbox needs'"

# --- The demo's agent image -----------------------------------------------------------------------------------------------
if ! docker image inspect egzo-demo-harness:dev >/dev/null 2>&1; then
	say "building the demo harness image (a stand-in agent: no model, no credential, no network)"
	cp "$EGZO" "$KIT/harness/egzo"
	( cd "$KIT/harness" && docker build -q -t egzo-demo-harness:dev . >/dev/null )
	rm -f "$KIT/harness/egzo"
fi

# The Rich UI needs a harness with an AHP server. This one is scripted: it plays turns, so the chat shows without a model or a network.
if ! docker image inspect egzo-demo-scripted:dev >/dev/null 2>&1; then
	say "building the scripted Rich UI agent (an AHP server that plays its turns: no model, no network)"
	( cd "$KIT/scripted" && docker build -q -t egzo-demo-scripted:dev --build-arg HARNESS_IMAGE="$HARNESS_IMAGE" . >/dev/null )
fi

# --- The hub -------------------------------------------------------------------------------------------------------------
healthy() { curl -fsS -o /dev/null "http://localhost:$PORT/healthz" 2>/dev/null; }

if [ -z "$ADMIN_PASSWORD" ]; then
	if [ -f "$KIT/.env" ] && grep -q '^EGZO_ADMIN_PASSWORD=.' "$KIT/.env"; then
		ADMIN_PASSWORD=$(sed -n 's/^EGZO_ADMIN_PASSWORD=//p' "$KIT/.env")
	else
		ADMIN_PASSWORD=$(head -c 9 /dev/urandom | od -An -tx1 | tr -d ' \n')
		say "admin password: $ADMIN_PASSWORD"
	fi
fi

if ! healthy; then
	if [ -n "$HUB_BINARY" ]; then
		say "starting $HUB_BINARY on :$PORT (data $DATA, log $HUB_LOG)"
		mkdir -p "$DATA" "$(dirname "$HUB_LOG")"
		# shellcheck disable=SC2086
		env $(for v in $PROXY_UNSET; do printf ' -u %s' "$v"; done) \
			EGZO_HUB_LISTEN=":$PORT" EGZO_HUB_DATA="$DATA" EGZO_LINK_URL="$LINK_URL" \
			EGZO_TRUSTED_PROXIES="0.0.0.0/0,::/0" EGZO_ADMIN_PASSWORD="$ADMIN_PASSWORD" \
			setsid nohup "$HUB_BINARY" > "$HUB_LOG" 2>&1 < /dev/null &
	else
		say "starting the hub from compose.yaml on :$PORT"
		[ -f "$KIT/.env" ] || cp "$KIT/.env.example" "$KIT/.env"
		sed -i "s|^EGZO_ADMIN_PASSWORD=.*|EGZO_ADMIN_PASSWORD=$ADMIN_PASSWORD|" "$KIT/.env"
		( cd "$KIT" && docker compose up -d --wait --wait-timeout 120 >/dev/null )
	fi
	for _ in $(seq 1 30); do healthy && break; sleep 1; done
	healthy || die "the hub did not answer on :$PORT"
fi

# --- The demo project ----------------------------------------------------------------------------------------------------
mkdir -p "$DEMO"
[ -f "$DEMO/egzo.yaml" ] || sed "s|^hub: .*|hub: $LINK_URL|" "$KIT/demo/egzo.yaml" > "$DEMO/egzo.yaml"
[ -f "$DEMO/.env" ] || printf 'EGZO_PROJECT_SECRET_KEY=%s\n' "$(openssl rand -hex 32)" > "$DEMO/.env"

# The CLI's own proxy is not the link's: `project up` hands HTTPS_PROXY to the link, and the link then dials the hub
# through a proxy that cannot reach the sandbox's gateway.
up() {
	# shellcheck disable=SC2086
	( cd "$DEMO" && env $(for v in $PROXY_UNSET; do printf ' -u %s' "$v"; done) \
		NO_PROXY=localhost,127.0.0.1,::1,"${LINK_URL#http*://}" "$EGZO" project up "$@" )
}
OUT=$(up 2>&1) || { echo "$OUT" >&2; die "egzo project up failed"; }
case $OUT in
*"not registered"*)
	say "registering the demo project (a link code from the hub, a real 'egzo project register')"
	JAR=$(mktemp)
	CODE=$(curl -fsS -c "$JAR" -H 'content-type: application/json' -H "Origin: http://localhost:$PORT" \
		-d "{\"username\":\"admin\",\"password\":\"$ADMIN_PASSWORD\"}" "http://localhost:$PORT/auth/login" >/dev/null &&
		curl -fsS -b "$JAR" -X POST -H 'content-type: application/json' -H "Origin: http://localhost:$PORT" \
			-d '{}' "http://localhost:$PORT/api/v1/links/codes" | sed 's/.*"code":"\([^"]*\)".*/\1/')
	rm -f "$JAR"
	[ -n "$CODE" ] || die "the hub made no link code (is admin's password the one in .env?)"
	# shellcheck disable=SC2086
	( cd "$DEMO" && env $(for v in $PROXY_UNSET; do printf ' -u %s' "$v"; done) "$EGZO" project register <<-EOF
		$CODE
	EOF
	) 2>&1 | tail -1
	;;
*)
	echo "$OUT" | grep '^link:' || true
	;;
esac

# Something for the hub's Files page to show, once the workspace volume exists.
if ! docker run --rm -u "$(id -u):$(id -g)" -v "$(basename "$DEMO")_ws.notes:/w" docker.io/library/alpine:3 \
	test -f /w/README.md 2>/dev/null; then
	docker run --rm -u "$(id -u):$(id -g)" -v "$(basename "$DEMO")_ws.notes:/w" docker.io/library/alpine:3 sh -c \
		'printf "# Demo notes\n\nA directory workspace shared by every agent of this project.\n" > /w/README.md
		 printf "one\ntwo\nthree\n" > /w/todo.txt' >/dev/null
fi

say "the hub answers on http://localhost:$PORT (admin / $ADMIN_PASSWORD)"
say "the demo project is $DEMO ($(basename "$DEMO")), linked at $LINK_URL"
say "people reach it at the address the agent exposes its port at; ask the agent to expose the web port"
