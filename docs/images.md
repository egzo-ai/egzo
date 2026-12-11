# Overriding base images

The stock harness images ([harnesses](harnesses.md)) are small: Ubuntu 26.04 with git, Python 3 (with `venv`), ripgrep, jq and curl, Node (its LTS, the official build), a browser and the harness. They all share one base image, `egzo-harness-base`, which carries everything but the harness itself. If your agents need a compiler, a
language runtime, `psql` or a linter, build an image of your own on top of the stock one and name it in the template.

## Extend a stock image

```dockerfile
# Dockerfile.agent
FROM ghcr.io/egzo-ai/egzo-harness-claude-code:latest

USER root
RUN apt-get update \
 && apt-get install -y --no-install-recommends build-essential postgresql-client \
 && rm -rf /var/lib/apt/lists/*
```

```console
$ docker build -f Dockerfile.agent -t registry.example/shop-agent:1 .
```

```yaml
agents:
  coder:
    harness: claude-code
    image: registry.example/shop-agent:1
    workspaces: [repo]
```

`image:` replaces the default image name; everything else about the harness stays: the entrypoint (`egzo agent run`),
hooks, MCP and the home volume. Use the same tag as your `egzo` version if you want to be sure the in-container
binary matches the CLI (`egzo version`; the stock images are tagged with it).

The stock images already carry a browser ([browsing](browser.md)): Chromium, the Playwright MCP server (`playwright-mcp` on the
`PATH`) and `certutil`. The harness registers the browser only when `playwright-mcp` is on the `PATH`, and `egzo agent run`
adds the project CA to Chromium's store when `certutil` is, so an image built `FROM` a stock one has both. An image that
removes them has no browser server rather than one that cannot start. The browser adds about 710 MB to the image
uncompressed (about 220 MB to what is pulled) on top of the bare harness. The images are built for linux/amd64 and
linux/arm64 from the same Dockerfile, but the browser has only been tried on amd64.

Rules for a derived image:

- **Keep the entrypoint.** Do not set your own `ENTRYPOINT`. It starts the session holder, which is what makes
  `agent attach`, messages and status work. Do not set `CMD` either.
- **Install as root, run as nobody in particular.** Egzo picks the agent's user, whatever `USER` says: your uid and gid,
  or on a rootless engine container root, which is you on the host ([who owns an agent's files](podman.md#who-owns-an-agents-files)).
  So tools must be world-readable and executable, and anything the agent writes must go to the workspace, `/tmp` or
  its home. `/home/agent` and `/workspace` are writable by everyone.
- **Do not bake secrets in.** Credentials come from the proxy. An image is not a place for a token, and nothing
  in it can be injected.
- **Network is the proxy.** `apt`, `pip` and `npm` at *run* time work only for hosts in the agent's profile ([sandboxing](sandboxing.md))
  (`allow: ["*.pypi.org", files.pythonhosted.org]`). Installing at *build* time, as above, needs no egress rule at
  all, and is the better place for tools.
- **Prefer the image to a runtime install.** Anything an agent installs into its home volume survives, but
  anything it installs system-wide does not, and an image gives every instance the same tools.

After changing the image tag, the template changes, so running instances become stale: `egzo project up`, `egzo agent rm`, spawn again.

## Let egzo build it

Instead of `image:`, give the agent a `build:`, with Compose's keys, and `egzo project up` builds the image:

```yaml
agents:
  coder:
    harness: claude-code
    build:
      context: ./agent            # relative to egzo.yaml; default "."
      dockerfile: Dockerfile      # relative to the context; default "Dockerfile"
      args: { PYTHON_VERSION: "3.13" }
      target: dev                 # optional
    workspaces: [repo]
```

As in Compose, `build: ./agent` is short for `build: { context: ./agent }`.

```dockerfile
# agent/Dockerfile
ARG EGZO_HARNESS_IMAGE
FROM ${EGZO_HARNESS_IMAGE}
USER root
RUN apt-get update \
 && apt-get install -y --no-install-recommends build-essential postgresql-client \
 && rm -rf /var/lib/apt/lists/*
```

- **`EGZO_HARNESS_IMAGE`** is a build argument egzo sets to the stock image of the agent's harness, at the CLI's version, so
  the `egzo` binary in the image always matches the CLI. The `custom` harness has none, and takes a `build:` instead of an
  `image:`. `build:` and `image:` exclude each other.
- **Built by content.** The image is tagged `localhost/egzo-build/<project>-<agent>:<hash>`, the hash covering the context (less
  what `.dockerignore` excludes), the Dockerfile, the arguments, the target and the harness image. `up` builds only when that
  tag is not on the engine, so an unchanged context is not built again. A changed one makes the agent's instances stale, as
  a new `image:` does. `up` removes the images earlier builds of the project left, and `project down` removes the project's.
- **Through the engine.** egzo sends the context to the engine's build endpoint: Docker builds with BuildKit, Podman with
  buildah. No `docker` or `podman` command and no buildx plugin is needed. The build's steps and output are printed by `up`.
- **Base images, on Docker.** Docker cannot fetch an image during a build that comes through its API, so egzo pulls the harness
  image first, and any other image the build reports missing, with your `docker login` credentials, then builds again.
- **`# syntax=` is not supported on Docker,** for the same reason. The built-in parser handles heredocs and `RUN --mount`.
- **The Dockerfile is trusted.** A build runs on the engine, outside the egress proxy: its `RUN` steps reach whatever the engine
  can, as when you build by hand.
- **Only `up` builds.** A spawn, from the CLI or [the hub](hub.md), uses the image `up` built. If it was removed since (`docker
  image prune`), the spawn says to run `egzo project up` again.

The rules above for a derived image apply to a built one too.

## Pin it

Use a version tag, not `latest`, for anything you share. A moving tag means two instances of one template can
differ.

## Docker inside an agent

Each stock harness image has a variant with Docker inside, `egzo-harness-<harness>-docker` (`harness/docker`): Ubuntu's Docker
engine, buildx and compose, and `sudo`. Its entrypoint starts the daemon before the harness when the agent can become root, which
it can when its template does not drop its capabilities:

```yaml
agents:
  builder:
    harness: claude-code
    image: ghcr.io/egzo-ai/egzo-harness-claude-code-docker:latest
    drop_capabilities: false
```

The daemon runs in the agent's own container, which takes an engine whose runtime is sysbox ([sysbox](sysbox.md)), or Kata ([Kata](kata.md)). Under
Kata the agent needs more than `drop_capabilities: false`: the capabilities and security options the daemon needs, which stay in its
VM guest ([capabilities](project-file.md#capabilities); under runc they are root on the host), and a home disk:

```yaml
agents:
  builder:
    harness: claude-code
    image: ghcr.io/egzo-ai/egzo-harness-claude-code-docker:latest
    runtime: { name: kata, disk: 16GB }
    drop_capabilities: false
    cap_add: [SYS_ADMIN, NET_ADMIN, SYS_PTRACE]
    security_opt: [seccomp=unconfined, apparmor=unconfined, systempaths=unconfined]
```

Under Kata the entrypoint remounts `/sys/fs/cgroup` read-write and puts the daemon's storage on the agent's home, in `~/.docker-data`,
which `disk:` makes a disk of its own. `disk:` is needed: overlayfs fails on Kata's shared folders, so without a disk the daemon
starts but no container does. `SYS_PTRACE` is for containers that run as a user other than root: the daemon bind-mounts their
`/proc/<pid>/ns/net`, which the kernel allows across users only with that capability. It also lets the agent trace any process
in its VM guest, other users' included (it could already trace its own). The images last as long as the home. Without sysbox or this recipe the daemon does not start and the
harness runs as usual.

The daemon's socket belongs to the agent's group, and `sudo` keeps the proxy and the
project CA, so pulls go through the agent's egress profile: allow the registries it needs. When the daemon does not start,
`/tmp/egzo-docker.log` says why; the daemon's own log is `/var/log/dockerd.log`. On sysbox its images live in the container, so they are gone when the agent is recreated.

The containers the daemon runs and the images it builds reach the world as the agent does: when it starts the daemon, the entrypoint
writes the agent's proxy into `proxies.default` of `~/.docker/config.json`, which the Docker client hands to every container
(`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`) and every build (as build arguments). The proxy's host name, `proxy`, is known only to the
agent's `/etc/hosts`, so the file names its address instead. It is written at every start, because the proxy's password is the
instance's, and the file's other keys (`auths`...) stay. The proxy takes `CONNECT` to port 443 only, as for the agent: plain
`http://` from a container fails.

The proxy passes HTTPS through untouched, except to the hosts of a service, where it fills in a credential or inspects the
requests: there it terminates TLS with the project CA, which the agent trusts and its containers do not. HTTPS from a container to
such a host fails until the container trusts the CA too, for example:

```console
$ docker run --rm -v /etc/egzo/ca/ca-bundle.crt:/etc/egzo/ca-bundle.crt:ro -e SSL_CERT_FILE=/etc/egzo/ca-bundle.crt alpine/curl https://api.example.com/
```

### egzo inside an agent

An agent with Docker can run egzo itself: a hub, projects of its own, agents of theirs. Two things about the sandbox get
in the way, and neither is about egzo:

- **A threaded cgroup.** The cgroup the sandbox runs in must be a plain domain cgroup. When it is a *threaded domain*
  (`cat /sys/fs/cgroup/cgroup.type` says `domain threaded`), the kernel enables no memory, cpu or pids controller below
  it, and every container that asks for a limit dies with `cannot enter cgroupv2 "/sys/fs/cgroup/docker" with domain
  controllers -- it is in threaded mode`, egzo's own sidecars included, so no project comes up. Nothing inside the
  sandbox repairs it: the kernel keeps a threaded cgroup threaded ("once threaded, the cgroup can't be made a domain
  again"), a child of it can only be `threaded` or `domain invalid` and cannot take a process, and its
  `cgroup.subtree_control` refuses a controller — so the usual fix for Docker in a container (create
  `/sys/fs/cgroup/init`, move the processes there, enable the controllers, which is also what Kata calls cgroup v2
  nesting) cannot run. The fix belongs where the VM is made: the container's cgroup has to be created as a domain
  cgroup inside the guest. A Kata guest runs systemd (`systemd.unit=kata-containers.target` is in its kernel command
  line) and the first thing to look at is which cgroup manager the agent uses for the container: `cgroupfs`, Kata's
  default, which writes the cgroup itself, or `--systemd-cgroup`, where systemd creates it as a transient scope. Until
  that is right, Docker can be given a runtime that drops the limits instead — `runc`, with `.linux.resources` removed
  from the OCI spec before it runs — which is a stopgap: agents then show `docker/nolimits` as their runtime, memory
  reads `0KiB`, and a template's `resources:` do nothing.
- **The agent's proxy.** `up` hands the project's link the CLI's `HTTPS_PROXY`, so that a link can reach a hub a company
  proxy is needed for. In an agent sandbox that proxy cannot reach the sandbox's own gateway, where a hub inside it
  answers, and the link fails with `proxyconnect tcp: lookup proxy`. Run `egzo project up` and `egzo project register`
  there with `HTTPS_PROXY` unset: the link then dials the hub directly, and the Docker client's own `proxies.default`
  can stay, so plain `docker run` in the agent keeps using the proxy.

[`hub/egzo-in-egzo`](https://github.com/egzo-ai/egzo-examples/tree/main/hub/egzo-in-egzo) is the whole recipe, scripts
included: a hub with a password, a demo project whose agents need no model and no credential, and the port exposed to
people.

## Building the stock images yourself

(See also [installing](install.md).)

```console
$ make images                   # builds egzo, egzo-harness-{claude-code,opencode,codex} and their -docker variants
$ EGZO_HARNESS_PREFIX=registry.example/team egzo agent spawn coder
```

`EGZO_HARNESS_PREFIX` moves where the default names are looked up, so a team can mirror the stock images.

**The release that built an image.** The egzo image and the harness images carry the label `ai.egzo.release`, the egzo release that
built them (`VERSION`, which `make images` and the release build pass), and an image `FROM` one of them inherits it. `egzo ps` points out an
agent whose image another egzo built (`image of egzo 0.9.0; this egzo is 1.0.0`), and the hub shows it on the agent: a hint, never a
refusal; a new spawn of a newer image is the fix. An image without the label says nothing.

## The `custom` harness

`harness: custom` takes any image and runs it as given:

```yaml
agents:
  linter:
    harness: custom
    image: docker.io/library/alpine:3
```

The sandbox still applies in full: the agent has its own network with the proxy as its only way out, no secrets, your uid and the
resource limits, and it runs under whatever runtime the engine defaults to (gVisor or sysbox, if that is what you set).

What you do not get is the harness integration. There are no hooks, no MCP tools and no home volume, so egzo judges activity from
how quiet the output is. Use `custom` to run a script, or a tool egzo has no integration for yet, such as `pi`.

When the image's entrypoint is `egzo agent run` (as `egzo agent run -- <your program>`), the agent is told what every agent is told: the
instructions the other harnesses give their model, written to a file whose path is in `EGZO_INSTRUCTIONS`. Give them to your model as its
system prompt. They name egzo's tools, which reach the control sidecar's MCP endpoint at `$EGZO_CONTROL_URL/mcp`, with
`$EGZO_AGENT:$EGZO_TOKEN` as Basic credentials: wiring them up is up to the image.

## ssh in an image of your own

The egzo harness images carry what `ssh` needs ([ssh to servers](sandboxing.md#ssh-to-servers)). In an image of your own: install `openssh-client`;
if the entrypoint is not `egzo agent run`, run `egzo agent ssh-setup` when the container starts (it writes the instance's identity and the servers of
its profile into `~/.ssh`). Nothing else: egzo gives the agent's user (the uid of whoever started the project) a passwd entry whose home is `$HOME`,
which ssh needs.
