# Installing and choosing an engine

## Supported platforms

**Linux** with Docker is the supported host in 1.0: Docker on amd64 and arm64, with gVisor, or with Kata. Rootless Podman and
sysbox are experimental: their CI cells run every spec but do not hold a release. Rootful Podman is unsupported in 1.0
([Using Podman](podman.md)). The specs run on a set of reference platforms in CI: every pull request runs a smoke set on each of
them, and the whole suite on gVisor, Kata and rootless Podman.

**Distributions:** CI tests on Ubuntu 26.04 only. Other distributions with a supported engine likely work, but are untested.

**Planned:** Windows through WSL2 (the Linux binary inside a WSL2 distro, with Docker Desktop) and macOS (with Docker
Desktop, Colima or OrbStack). Neither is supported yet; see
[#147](https://github.com/egzo-ai/egzo/issues/147). There is no plan for a native Windows binary.

## Get egzo

Egzo is a single static binary. The installer downloads the one for your machine (Linux, amd64 or arm64), checks it against
the release's `SHA256SUMS` and puts it in `~/.local/bin` (`/usr/local/bin` as root), with no sudo:

```console
$ curl -fsSL https://github.com/egzo-ai/egzo/releases/latest/download/install.sh | sh
```

It says when that directory is not on your `PATH`, prints the installed version and the next step, `egzo system check`. Run
it again to upgrade. Variables change what it does:

| variable | default |
|---|---|
| `EGZO_VERSION` | the latest release, e.g. `EGZO_VERSION=0.16.0` for that one |
| `EGZO_INSTALL_DIR` | `~/.local/bin`, or `/usr/local/bin` when run as root |
| `EGZO_RELEASES_URL` | `https://github.com/egzo-ai/egzo/releases`; a mirror laid out the same way (`latest/download/`, `download/<version>/`) |

```console
$ curl -fsSL https://github.com/egzo-ai/egzo/releases/latest/download/install.sh | EGZO_INSTALL_DIR=$HOME/bin sh
```

To read the script before running it, download it first:

```console
$ curl -fsSLO https://github.com/egzo-ai/egzo/releases/latest/download/install.sh
$ less install.sh
$ sh install.sh
```

### Download by hand

Each [release](https://github.com/egzo-ai/egzo/releases) has `egzo-linux-amd64`, `egzo-linux-arm64`, `install.sh` and a
`SHA256SUMS` file. Download the binary for your machine, check it, make it executable and put it on your `PATH`:

```console
$ curl -fsSLO https://github.com/egzo-ai/egzo/releases/latest/download/egzo-linux-amd64
$ curl -fsSLO https://github.com/egzo-ai/egzo/releases/latest/download/SHA256SUMS
$ sha256sum --ignore-missing -c SHA256SUMS
$ install -m 0755 egzo-linux-amd64 ~/.local/bin/egzo      # or /usr/local/bin with sudo, any directory on your PATH
$ egzo version
```

That is all the CLI needs. It talks to your container engine, and pulls the images it uses the first time you
`egzo project up` or `egzo agent spawn`: the sidecar image `ghcr.io/egzo-ai/egzo:<version>` and the harness image
`ghcr.io/egzo-ai/egzo-harness-<name>:<version>` for each harness you use. The CLI always uses the images tagged with its
own version, so the CLI and the sidecars cannot drift. To pull from another registry (a mirror), set
`EGZO_HARNESS_PREFIX`. If an image cannot be pulled, `egzo agent spawn` says which image and how to override it.

> The releases are early (0.x): see the [1.0.0 milestone](https://github.com/egzo-ai/egzo/milestone/1).

### Verify the signatures

Releases after 0.16.0 are signed with [cosign](https://docs.sigstore.dev/cosign/system_config/installation/), keyless: the
signing certificate names the release workflow itself (`release.yml` in `egzo-ai/egzo`, at the version's tag), issued from
GitHub's OIDC token, and every signature is recorded in Sigstore's public log. There is no key to trust. The release has
`SHA256SUMS.sigstore.json`, a signature bundle for `SHA256SUMS`, and the checksums in turn cover the binaries and `install.sh`. With cosign 3 or
later:

```console
$ v=<version>      # the release you downloaded, e.g. from `egzo version`
$ curl -fsSLO https://github.com/egzo-ai/egzo/releases/download/$v/SHA256SUMS.sigstore.json
$ cosign verify-blob SHA256SUMS --bundle SHA256SUMS.sigstore.json \
    --certificate-identity "https://github.com/egzo-ai/egzo/.github/workflows/release.yml@refs/tags/$v" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
$ sha256sum --ignore-missing -c SHA256SUMS
```

Each image is signed by the digest its tags point to (the multi-architecture index), for example the sidecar image:

```console
$ cosign verify ghcr.io/egzo-ai/egzo:$v \
    --certificate-identity "https://github.com/egzo-ai/egzo/.github/workflows/release.yml@refs/tags/$v" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The same works for `ghcr.io/egzo-ai/egzo-hub` and every `ghcr.io/egzo-ai/egzo-harness-*` image.

## Pick an engine

Egzo uses the engine `DOCKER_HOST` points at, like the docker CLI (default `/var/run/docker.sock`). There is no engine
setting in `egzo.yaml`, and egzo takes your engine as it is: whatever runtime, log driver, storage or network defaults you
configured are used without complaint. A few configurations are tested and officially supported, and others may well work.

| engine | status |
|---|---|
| Docker (rootful), amd64 and arm64 | supported; the engine the specs run against; use this first |
| Docker with gVisor | supported, with a tradeoff; see [Using gVisor](#using-gvisor) |
| Docker with Kata Containers | supported; see [Using Kata Containers](#using-kata-containers) |
| Docker with sysbox | experimental; see [Using sysbox](#using-sysbox) |
| Rootless Podman | experimental; see [Using Podman](podman.md) |
| Rootful Podman | unsupported in 1.0; see [Using Podman](podman.md) |

Agents run as your uid and gid on a rootful engine, and as container root, which is your uid on the host, on a rootless one
([who owns an agent's files](podman.md#who-owns-an-agents-files)). egzo never mounts the engine socket into an agent. Anything that can reach the engine
socket is root-equivalent on a rootful engine, so a rootless engine is the safer host.

### Using rootless Podman

Start Podman's user socket and point `DOCKER_HOST` at it: see [Using Podman](podman.md#rootless-podman).

### Using rootless Docker

Rootless Docker is not a reference platform: no CI cell runs the specs on it. A manual run (Docker 29.1.3,
`dockerd-rootless-setuptool.sh`, 2026-11-29) passed `egzo system check`, cloned a git workspace and ran agents that wrote their
workspaces, with the same file ownership as rootless Podman: [who owns an agent's files](podman.md#who-owns-an-agents-files).
Point `DOCKER_HOST` at `unix://$XDG_RUNTIME_DIR/docker.sock`.

### Using gVisor

gVisor is a choice for the engine: everything the engine starts for egzo runs under its default runtime, unless a template names
another for its agents ([`runtime:`](project-file.md#runtime)). [Using gVisor](gvisor.md) covers why you would, what it costs, the two `runsc` flags egzo needs, and why.

### Using sysbox

The same choice, with a different trade: sysbox puts every container in a Linux user namespace, so root in a container is not
root on the host, and it virtualizes `/proc` and `/sys`. It is rootful Docker only. [Using sysbox](sysbox.md) covers what that
gives an egzo agent (and what it does not), the install, and the kernel the link sidecar needs.

### Using Kata Containers

Kata gives each agent a VM with a kernel of its own. It is registered as one more runtime, not the default, and a template names it
for its agents (`runtime: kata`); egzo's own containers stay on the default. [Using Kata Containers](kata.md) covers the install,
disks for an agent's own volumes, and what differs under a VM.

## Check the setup

(When something fails, [troubleshooting](troubleshooting.md) is the next page; [the security model](security.md) explains
why a rootless engine, or a sandboxed runtime such as gVisor or sysbox, matters.)

```console
$ egzo system check
```

It tells you whether the engine answers, whether it is rootless, which OCI runtime the engine's containers run under (`runsc` is gVisor, `sysbox-runc` is sysbox), whether the engine
creates internal networks that the host is not on (the sandbox depends on it; on Docker it takes Docker 28 or later), whether the engine's default log driver can be read back and
followed, and whether the egzo image can run git. Each line is ok, warn or fail, and the exit code is non-zero if any check fails.

### Logging

egzo does not choose a log driver or set log options: every container gets **the engine's default logging**, which is
your choice (journald is common). Two things follow.

- **Bound the logs yourself.** Docker's default `json-file` driver keeps logs forever, so set `log-opts` with `max-size`
  and `max-file` in `/etc/docker/daemon.json` (or use the `local` driver, or journald with its own retention), and for
  Podman `log_size_max` in `containers.conf`. A new default applies to containers created afterwards: run `egzo project up`
  again after recreating them. `egzo system check` warns when the default is a `json-file` with no limit.
- **The default must be readable.** egzo reads container logs back: for the git jobs, for `egzo logs`, and for the agents'
  status that a project's link follows. `json-file`, `local` and `journald` work on Docker, `k8s-file` and `journald` on Podman. The
  `none` driver, and Podman's `passthrough`, cannot be read, so `egzo system check` fails on them. Docker's remote drivers
  (`syslog`, `gelf`, `fluentd`, `awslogs`, ...) are read through Docker's local cache of them, which works unless it is
  turned off. See [Troubleshooting](troubleshooting.md#container-logs).

## Building from source

For development, or to run something that is not released. You need Go 1.27 or later, Docker (to build images) and `make`:

```console
$ git clone https://github.com/egzo-ai/egzo && cd egzo
$ make build            # bin/egzo
$ make images           # builds the sidecar image and the harness images locally
$ bin/egzo version
```

`make images` builds `ghcr.io/egzo-ai/egzo:<version>`, `ghcr.io/egzo-ai/egzo-harness-{claude-code,opencode,codex,pi}:<version>` and
the variant of each with Docker inside (`egzo-harness-<harness>-docker`)
in your local engine, so a built `egzo` finds them without pulling. Put `bin/egzo` on your `PATH`, or run it by path.
