# Using gVisor

[gVisor](https://gvisor.dev) is an optional layer under egzo. Everything the engine starts for egzo, agents and sidecars alike,
runs under the engine's default runtime, unless a template names another for its agents ([`runtime:`](project-file.md#runtime)).
Making that default gVisor's `runsc` is a decision for the host, and `egzo system check` reports which runtime is in use. A host
that has `runsc` as a runtime but not as its default can give it to some templates only, with `runtime: runsc`. ([Using sysbox](sysbox.md) and
[Using Kata Containers](kata.md) cover the other sandboxed runtimes egzo supports.)

gVisor is supported on Docker, one of the platforms supported in 1.0 (with Docker on amd64 and arm64, and Kata; sysbox and
rootless Podman are experimental). Its CI cell, `docker-gvisor`, runs the whole suite on every pull request and on `main`, and
is required on both: a red `docker-gvisor` holds a release ([specs/README.md](../specs/README.md#in-ci)). On Podman it is untested.

## Why gVisor

A normal container shares the host's kernel: every system call an agent makes is answered by the host kernel, so a bug in that
kernel is a way out of the container. gVisor puts a second kernel, written in Go and running in user space, between the agent
and the host. The agent's system calls are answered by gVisor, and only a small, filtered set reaches the host kernel.

For egzo this matters because an agent runs code that nobody reviewed: what the model writes, what a dependency installs, what a
web page tells it to run. egzo's own barriers (an internal network per agent, the proxy as its only way out, a workspace the
agent cannot leave) are enforced by the engine and the host kernel. gVisor adds a barrier against an escape through the kernel
itself. It reduces that risk and does not remove it; see [the security model](security.md).

## Performance impact

System calls are interpreted by gVisor instead of going straight to the kernel, so anything that makes many of them is slower:

- **File access** goes through gVisor's file proxy (the gofer). Large builds, package installs, `git status` on a big tree, and
  file watchers are noticeably slower, and inotify over mounted directories behaves differently from a normal container.
- **Networking** has some overhead, and a lot more of it if gVisor's own network stack is used (egzo needs the host network
  option below, which avoids part of that cost).
- **CPU-bound work** (compiling, running tests once the files are read) runs at nearly full speed.
- **Start-up** of each container takes a little longer.

We have not measured these numbers for egzo's workloads. If your agents spend their time on large trees or many small files,
try one before you commit to it.

Some terminal behaviours differ too (Ctrl-D at the start of a line, `tty` in `docker exec -it`): see [Known differences](#known-differences).

## How to use

1. Install `runsc`. Use a recent release: the OpenCode terminal needs `release-20261012` or later.
2. Register it with Docker, with two flags:

   ```console
   $ sudo runsc install -- --network=host --host-uds=open
   ```

   This adds the `runsc` runtime to `/etc/docker/daemon.json`.
3. Make it the engine's default runtime: add `"default-runtime": "runsc"` to the same file, then restart Docker
   (`sudo systemctl restart docker`).
4. Check it: `egzo system check` should name `runsc` as the runtime.

Without both flags egzo starts, but things fail in the two ways described next.

## Why the flags are required

**`--network=host`: names must resolve.** egzo's containers find each other by name on each project's network (an agent finds
`control` and `proxy` in its `/etc/hosts`, but the relay and the sidecars ask the engine). On a
Docker network the name is answered by Docker's embedded DNS server, which listens on `127.0.0.11` inside the container's network
namespace. gVisor's default network (`sandbox`) runs a network stack of its own inside the sandbox, which cannot reach that
listener: every lookup is refused, and the sidecars could not resolve the hosts the proxy dials either. The gVisor FAQ describes
the problem ("DNS doesn't work on a Docker user defined bridge network") and the issue is open
([google/gvisor#7469](https://github.com/google/gvisor/issues/7469)). Tried and not working: `--reproduce-nat` (needs the legacy
iptables interface; on an nftables host no container starts) and `--reproduce-nftables` (containers start, names still do not
resolve). With `--network=host` the sandbox uses the host kernel's network stack, names resolve, and the syscall
interception stays. What is lost is gVisor's own network stack as a second barrier against bugs in the host's network stack;
gVisor documents this mode as decreasing the isolation from the host. egzo's isolation does not rest on it: each agent is alone
on an internal network with the proxy as its only way out, enforced by Docker and the kernel as for any other runtime.
The sidecars ask for IP forwarding off (`net.ipv4.ip_forward=0`); gVisor applies it to its own view (`/proc/sys` reads 0 inside) but
not to the container's kernel network namespace, which keeps forwarding on. That does not reopen the route on this setup: without
`--net-raw` a sandboxed process cannot open a raw socket, and a route an agent adds is not used, so it cannot address a packet to a
sidecar for a destination beyond it.

**`--host-uds=open`: the link must reach the engine.** A [linked project](hub.md) runs a small sidecar, the link, that talks to
the engine through its socket (`/var/run/docker.sock`), bind-mounted into the container. By default gVisor does not let a sandboxed
process connect to a Unix socket of the host: `connect()` fails with "connection refused" even though the file is there and its
permissions are right, so the link reports "Cannot connect to the Docker daemon". `--host-uds=open` lets processes in the sandbox
connect to host sockets that are mounted into it (it does not let them create sockets on the host). Only a container that is given
a host socket is affected, which here is the link alone. The link holds the engine's socket either way, which is as much as root
on the host, so what gVisor could add around it is small. A project that is not linked does not need this flag.

## Known differences

Found on runsc release-20261012 (2026-10-17). Ctrl-D is a gVisor bug, not an egzo one, and is open; the rest is explained below.

egzo runs a harness's TUI on a pty it creates inside the container (the session holder, `egzo agent run`).

### OpenCode's TUI did not start on runsc release-20260921

On release-20260921 OpenCode wrote a burst of terminal palette queries and drew nothing more, on any pty made inside the sandbox (even
`script -qfc opencode /dev/null`); on a pty made by the engine (`docker exec -it`) it drew. On **release-20261012** it draws on both, and
the specs pass. So a gVisor older than that cannot run OpenCode under egzo; Claude Code worked on both. Nothing is marked in the specs: the
CI installs the release pinned in `scripts/ci-engine.sh` (`GVISOR_VERSION`), and the weekly bump workflow proposes the newest one.

### Ctrl-D at the start of a line does not end a program's input

A program on a pty that a Go program made (egzo's session holder, `creack/pty`) does not see end of input when `^D` is written to
the master at the start of a line. Reproduced without egzo with a 50-line Go program that starts `sh -c 'while read l; …; echo eof-seen'`
on a pty and writes `\x04`: `eof-seen` appears under runc and not under runsc, through an `os.File` write and through a blocking
`write(2)`. `script` (a C `openpty`) delivers it under runsc, so it depends on how the pty is made. The spec
`test_end_of_input_typed_at_the_start_of_a_line_reaches_the_program` is a strict xfail on the gVisor platform.

### `tty` says "not a tty" in `docker exec -it`

Not a bug of egzo, and not a failure: under gVisor the terminal of an exec is a host file descriptor, not a `/dev/pts/N` entry
(`ls -l /proc/self/fd/0` shows `host:[4]`), so `tty` finds no name while `[ -t 0 ]` is true and `stty size` works. The spec
`test_exec_with_a_terminal_…` tests `[ -t 0 ]`, which says what it means on every engine.

### File watching across agents

Each agent is a sandbox of its own, and gVisor's inotify sees only the changes made in its own sandbox: a change another agent makes to a
shared workspace is an external one, which a read sees but no inotify event reports. So a dev server or a test runner in watch mode does
not see what another agent writes; what an agent writes itself is seen. gVisor's mount hints, which carry these events, apply only
between the containers of one sandbox. The spec
`test_an_agent_watching_a_shared_workspace_sees_what_another_agent_writes_there` is a strict xfail on `docker-gvisor`.

### Files copied with `docker cp` are not there

gVisor keeps its own view of the container's root filesystem: a file `docker cp` writes into a running gVisor container is not visible
inside it. The specs that copied a helper script (`browser`, `proxy` isolation) now write it through the container's own shell
(`Engine.put_file`). Copying into a workspace goes into an engine volume, which gVisor does see.
