# Using Podman

egzo works with **rootless Podman**, which is experimental ([what that means](install.md#pick-an-engine)). **Rootful Podman** is
unsupported, because of a netavark bug that makes outbound connections fail at random ([below](#rootful-podman-outbound-connections-fail-at-random)):
use Docker or rootless Podman.

## Rootless Podman

Start Podman's user socket and point `DOCKER_HOST` at it:

```bash
systemctl --user enable --now podman.socket
export DOCKER_HOST=unix://$XDG_RUNTIME_DIR/podman/podman.sock
```

### Who owns an agent's files

A rootless engine runs in a user namespace of yours: uid 0 in a container is you on the host, and the container's other uids are
your subordinate ids (`/etc/subuid`, from 100000 up on a default Ubuntu). egzo picks the agent's user on every engine, whatever the
image's `USER` says: your uid and gid on a rootful engine, and `0:0` on a rootless one, which is you. It sets no user namespace mode
(no `--userns`, no `keep-id`). On a rootless engine:

| | in the container | on the host |
|---|---|---|
| the agent, its prep containers (clone, worktree) | `0:0`, with no capabilities and `no-new-privileges` | you |
| what the agent writes in a directory workspace or a git worktree | `0:0` | you |
| what you copy in as `0:0` (`podman run -u 0:0`, `podman cp`) | `0:0` | you |
| a job's command ([jobs](jobs.md#the-job-container)) | `65532:65532`, with no capabilities and `no-new-privileges` | a subordinate id of yours |

A job is the exception to container-root: it has no host-mounted writable path, and its bundle and egzo's helper are copied in
owned by container root. Running it as `0:0` would let it change or replace them, so it runs as the fixed non-zero `65532:65532`
(inside your default subordinate range) on every engine; what it writes goes only to its tmpfs.

So you can read and edit a workspace's files on the host, and an agent can edit what you put there: both are the same uid. The volumes are
under `~/.local/share/containers/storage/volumes/<volume>/_data` (`podman volume inspect --format '{{.Mountpoint}}'`), though
`podman cp` through a container that mounts the volume is the way that also works with a remote engine ([workspaces](workspaces.md#directory-workspaces)). egzo mounts nothing of your machine into an agent, except the [directories you name](workspaces.md#directories-of-the-host).

Root in the container is only you, and only while it holds no capability, so it can do nothing to your files that you could not.
What it can do that a rootful agent cannot is write the image's own root-owned files (`/etc`, `/usr`) in its container, which a
new container undoes.

**Why not the image's user.** An image's user (say uid 1000) is a subordinate uid on the host: what it wrote would be owned by
100999, which you cannot edit without `podman unshare`, and it could not write the volumes egzo makes, which belong to container root.
`keep-id` would map you to your own uid inside, like a rootful engine, but it is Podman only and makes container root a subordinate uid.
So an image's `USER` is ignored here as on a rootful engine ([derived images](images.md)).

### A template's `runtime:`

egzo refuses a template's [`runtime:`](project-file.md#runtime) on Podman: `egzo project check` fails it and `egzo project up`
stops before it changes anything. egzo asks for a runtime through Podman's Docker API, which ignores it
([containers/podman#30082](https://github.com/containers/podman/pull/30082)), so the agent would run under Podman's default runtime
(crun, usually) instead. Agents on Podman always run under its default.

gVisor on rootless Podman is untested. Sysbox does not apply to Podman at all: it is a runtime registered with rootful Docker
([Using sysbox](sysbox.md)).

### Networking

An agent cannot reach the host through its network: the gateway of a rootless network is an address in Podman's own network
namespace, where nothing of the host listens, and Podman's internal networks forward nothing out of their subnet, even to a container
that adds a route of its own. The Docker option egzo sets so that the host has no address on an internal network
(`com.docker.network.bridge.gateway_mode_ipv4`, see [the security model](security.md)) is unknown to Podman, which ignores it.

Rootless Podman forwards a published port to one of a container's networks, chosen at random at each start. egzo's relay for
[local ports](project-file.md#local-ports) handles it: it listens on both its networks and checks the agent's address, never the network.

A proxy that cannot resolve or reach a host (`dial tcp: lookup github.com: i/o timeout`) has been seen on rootless Podman too, rarely. It
looks like the rootful bug below, since rootless Podman also puts the proxy on a netavark bridge, but that is not confirmed.

## Rootful Podman: outbound connections fail at random

A netavark bug, not an egzo one: [containers/netavark#1497](https://github.com/containers/netavark/issues/1497), fixed on netavark's
main branch by [5d96959](https://github.com/containers/netavark/commit/5d969595efeaf20b30ddaa135f43bbc7c95d3a19), but in no release yet
([#2](https://github.com/egzo-ai/egzo/issues/2) tracks it). Netavark leaves a `/run/sysctl.d/10-netavark-<bridge>.conf` with
`forwarding = 0` behind when an internal network is removed, bridge names are reused, and `systemd-sysctl` applies the stale file to the
next network that gets the name, racing with netavark's own setup.

**What you see.** The project's proxy cannot dial out: `egzo proxy log` shows `decision: error`, `reason: dial … i/o timeout`. A project
that comes up broken stays broken; one that comes up working keeps working. An `up` after a `down` can hit it by itself.

**To confirm** on a failing host: list `/run/sysctl.d/10-netavark-*.conf` and compare the names with the bridges whose
`net.ipv4.conf.<bridge>.forwarding` is `0`.

Other problems that look similar but are not this one: Docker next to rootful Podman with netavark's nftables driver (Docker's forwarding
block leaves Podman containers without connectivity: set netavark's `firewall_driver = "iptables"` in `containers.conf`, or add an accept
rule), and a firewall reload, which deletes netavark's rules until `podman network reload`.

## Rootful Podman on AppArmor hosts: `exec` cannot reach the container's processes

Host-level (seen on Ubuntu 26.04, Podman 5.7.0, crun, AppArmor profile `containers-default-0.66.0`), not an egzo bug as far as we can
tell; tracked in [#144](https://github.com/egzo-ai/egzo/issues/144).

Once a container has `no-new-privileges` (egzo sets it on every container), the processes `podman exec` starts and the container's own
processes are in different AppArmor contexts: `containers-default-0.66.0` for init and the container's processes,
`containers-default-0.66.0//&crun (mixed)` for an exec'd one. They cannot ptrace or signal each other, even with the same uid:

```bash
sudo podman run --rm --init --user 1001:1001 --security-opt no-new-privileges alpine:3 \
    sh -c 'ls -l /proc/1/exe; echo x > /proc/1/fd/1'     # Permission denied on both
```

Without `no-new-privileges`, or with `--security-opt apparmor=unconfined`, both work. Docker and rootless Podman are not affected.

**What breaks.** Processes the agent's own tree starts are in one context and work. What breaks is a process started through `exec` (an
operator's `egzo agent exec`) acting on one the container started: reading another process's working directory, writing to
`/proc/1/fd/1`, and the browser (`kill EACCES` in the MCP client).

**Workaround.** Set `apparmor_profile = "unconfined"` in `containers.conf`.
