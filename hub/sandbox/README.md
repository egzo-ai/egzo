# egzo inside an agent sandbox

The egzo hub, and a project linked to it, running **inside one egzo agent**. It is like the [quick start](../../docs/quick-start.md) on a machine
that is itself a sandbox: useful to try the hub without a second machine, or to give an agent its own hub to
experiment with.

What you get, on the sandbox's `:8080`:

- a hub, with `admin` and a password you know;
- a demo project, `demo`, linked to it by a real `egzo project register`;
- two templates whose agents are a stand-in TUI: no model, no credential, no network, so nothing costs a model call.
  `coder` answers a line or two and reports `working`/`idle` to egzo, so the hub's status feed and agent pill move;
  `shell` is a small shell;
- a template with the hub's **Rich UI** chat, `scripted`, whose turns are played by a scripted AHP server: no model, no
  credential, no network either;
- a directory workspace `notes`, with two files, for the Files page.

## What the sandbox needs

**Docker inside the agent.** The daemon runs in the agent's own container, which takes an engine whose runtime is sysbox
or Kata. The recipe — `drop_capabilities: false`, the capabilities and security options the daemon needs, a home disk for
its storage — is [Docker inside an agent](../../docs/images.md#docker-inside-an-agent),
and egzo's `-docker` harness images have the daemon and `sudo`.

The agent also needs `egzo` on its `PATH` (the harness images have it) and a port it may serve, `web: 8080/http`, so
people can reach the hub.

## Quick start

From inside the agent, in this directory:

```sh
cp .env.example .env        # set EGZO_ADMIN_PASSWORD
./setup.sh
```

It prints the two addresses. Open `http://localhost:8080` from a shell of the sandbox, or expose the port and open it in
your browser: the agent asks egzo to `expose` its `web` port, and the address it gets works for anyone signed in to the
hub that runs the sandbox.

Then look around: **Agents** has the templates and a **Spawn agent** dialog; an agent's page has **Attach** /
**Go to terminal**, and the terminal opens in the sidebar and stays while you browse; **Files** shows `notes`;
**Graph**, **Network**, **Members** and **Advanced** are there too. In the `coder` terminal, type `help`, `count`, or
`what time is it`.

## The Rich UI chat

The `scripted` template is a **fake harness**: in place of OpenCode it runs a **scripted AHP server**, so the hub's chat has
an agent to show with nothing behind it. Spawn it with **Rich UI** (the spawn dialog's checkbox, or
`egzo agent spawn scripted NAME --ahp`), open its page and type: the turn thinks, calls one tool and answers in Markdown
with a code block, with the tokens it "used". A prompt saying `wait` runs until you stop it, one saying `fail` ends in an
error, and one saying `test` runs a shell command.

Everything is in `scripted/`, and `setup.sh` builds it:

- `main.go` is the scripted AHP server of egzo's own e2e tests (`hub/e2e/server/ahp.go`), standalone. It speaks AHP's
  JSON-RPC on stdin and stdout, one message a line, which is what `egzo agent ahp` relays between the hub and the harness in
  the container. It plays the turns the prompt asks for, and takes the main session egzo named from `~/.egzo/ahp.json`.
- `egzo` is a wrapper: the image's real binary moves to `egzo-real`, and `agent ahp` runs `fake-ahp` while everything else
  runs the real egzo — so the agent starts, and its status and terminal work as for any agent.
- `opencode` stands in for the TUI and its server: egzo's setup calls it (`service start`, `api POST /api/session`) and
  starts the TUI on the main session. The stand-in writes the ready file `egzo agent run` waits for, takes the terminal into
  raw mode and prints the `·` it looks for (that is what makes egzo call the agent ready), says `egzo state idle` as a
  harness's plugin would — without it the hub shows the agent as `starting` for ever — and then waits.
- `Dockerfile` builds `fake-ahp` from `main.go` and puts the three into the stock OpenCode harness image. The first build
  pulls that image and Go's.

The agent's terminal waits: there is nothing behind it but the chat.

Two things it needs from what is around it:

- **the harness image's egzo must be the same build as the CLI and the project's sidecars.** Against another release the chat
  connects and stays on "Connecting" for ever, and says nothing. `dev` is a build of your own (`make images` in egzo), which
  is what `EGZO_HARNESS_IMAGE` defaults to; name a release to run one.
- a task handed at spawn (the dialog's, or `-m`) does nothing here: it arrives as `egzo agent ahp --prompt`, which this
  harness does not take. Spawn it without one and type in the chat.

Real harnesses cannot communicate because the proxy inside egzo cannot be chained to a proxy itself. It is better to use fake harnesses for now inside egzo.

## The two addresses

- **`http://localhost:8080`** is what people use, in the sandbox itself or through the exposed port.
- **`http://172.17.0.1:8080`** is what the project names in `hub:`: its link runs in a container, where `localhost` is
  the link itself, and `172.17.0.1` is the sandbox's Docker bridge gateway. On rootless Podman, or a sandbox whose
  gateway differs, pass `LINK_URL=...` to `setup.sh` and name the same address in the project file.

## If the agent reaches the world through a proxy

`egzo project up` hands the project's link the CLI's `HTTPS_PROXY`, and a proxy cannot reach the sandbox's own gateway,
where the hub answers. `setup.sh` runs `up` and `register` with the proxy variables unset for that reason. The Docker
client's own `proxies.default` in `~/.docker/config.json` is left alone, so `docker run` in the agent keeps using the
proxy.

### A project whose agents need the internet

The demo project reaches nothing: its agents are stand-ins with no model. A project inside the sandbox whose agents need
the internet (Claude Code, OpenCode) needs its proxy sidecar to reach the outside through the sandbox's proxy. `egzo
project up` gives the proxy sidecar the HTTP proxy named in `EGZO_UPSTREAM_PROXY`; set it to the sandbox's `HTTPS_PROXY`
with the proxy's address instead of its name, because the project's containers cannot resolve the sandbox's `proxy` name:

```sh
OUTER=${HTTPS_PROXY:?the sandbox's proxy}
OUTER_HOST=${OUTER#*://}; OUTER_HOST=${OUTER_HOST##*@}; OUTER_HOST=${OUTER_HOST%%:*}
OUTER_IP=$(getent ahostsv4 "$OUTER_HOST" | awk 'NR==1 {print $1}')
export EGZO_UPSTREAM_PROXY=$(printf '%s\n' "$OUTER" | sed "s|//$OUTER_HOST:|//$OUTER_IP:|")
export EGZO_UPSTREAM_RESOLVES=1     # the sandbox has no DNS: the outer egzo proxy resolves and enforces policy
./setup.sh
```

For your own project in the same sandbox, run `egzo project up` with both variables set, and trust the certificates the
outer proxy uses for the TLS it terminates by naming the sandbox's CA bundle in the project's `egzo.yaml`:

```yaml
proxy:
  upstream:
    ca: /etc/egzo/ca/ca-bundle.crt
```

`setup.sh` only unsets the proxy variables for the hub's link and registration, so both variables reach the project's
proxy sidecar. `EGZO_UPSTREAM_RESOLVES=1` (unset or `0` disables it) is only for an upstream that is itself an egzo proxy like this
sandbox's: the
inner proxy still checks egress profiles and host names, refuses a locally private answer, and only when local DNS has no
answer (the sandbox has none) lets the outer proxy resolve the destination and enforce its own egress policy.
`EGZO_UPSTREAM_PROXY` and `EGZO_UPSTREAM_RESOLVES` are read from the environment of `egzo project up`, not stored in
`egzo.yaml`: export both whenever you run `up` (without them a later `up` removes the upstream).

## Working on the hub's own UI

Build the hub from source and run it as a process instead of the image: it restarts in a second, and the browser session
survives.

```sh
cd /path/to/egzo && make hub-build
HUB_BINARY=/path/to/egzo/bin/egzo-hub ADMIN_PASSWORD=the-one-you-set ./setup.sh
```

After a change to `hub/web/src`, `make hub-build` again, then kill and rerun the same command (it starts the hub when
nothing answers on `:8080`). `make hub-web-test` (Vitest) and `make hub-test` (Go) are the ordinary checks.

## Cleaning up

```sh
./down.sh                       # the project, then the hub
./down.sh --everything          # and the hub's database and the project's volumes
```

## The files

| | |
|---|---|
| `setup.sh`, `down.sh` | the recipe: the harness image, the hub, the project |
| `compose.yaml`, `.env.example` | the hub, when it runs as the image (`dev` by default; set a release tag there to run one) |
| `harness/` | the stand-in agent image (`Dockerfile`, `demo-tui`) |
| `scripted/` | the scripted Rich UI agent: the AHP server (`main.go`), the `egzo` wrapper, the `opencode` stand-in, the image |
| `demo/egzo.yaml` | the demo project, copied to `$DEMO` (default `/tmp/egzo-sandbox/demo`) |
