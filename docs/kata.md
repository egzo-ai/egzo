# Using Kata Containers

[Kata Containers](https://katacontainers.io) runs each container in a lightweight virtual machine of its own, with its own kernel.
Unlike [gVisor](gvisor.md) and [sysbox](sysbox.md), it is not meant to be the engine's default runtime: it is registered with the
engine as one more runtime, and a template names it for its agents ([`runtime:`](project-file.md#runtime)):

```yaml
agents:
  coder:
    harness: claude-code
    runtime: kata
```

egzo's own containers (the control sidecar, the proxy, the link, the relays, the helpers) always run under the engine's default:
they are trusted code, and a VM each would cost memory and start time for nothing.

Kata is tested on rootful Docker, with the Rust runtime and QEMU (Kata 4.4.0). On Podman egzo refuses a template's runtime, Kata
included ([Podman](podman.md), #353).

## Why Kata

A normal container shares the host's kernel, so a bug in that kernel is a way out of it. gVisor answers an agent's system calls with
a kernel of its own in user space; Kata gives the agent a real Linux kernel in a VM, and what stands between the agent and the host is
the hypervisor (KVM). An agent that becomes root in its container, or finds a kernel bug, is root in its guest, not on your machine.
That is also what lets an agent run [Docker of its own](#docker-inside-an-agent) with the capabilities a daemon needs: they stay in
the guest. It reduces the risk and does not remove it; see [the security model](security.md).

## Installing Kata

Kata needs KVM: `/dev/kvm` on the host (a bare-metal machine, or a VM with nested virtualization).

1. Install a release from [Kata's releases](https://github.com/kata-containers/kata-containers/releases): the static archive
   `kata-static-<version>-<arch>.tar.zst` unpacks under `/opt/kata`.

   ```console
   $ sudo tar --zstd -xf kata-static-4.4.0-amd64.tar.zst -C /
   ```

2. Register it as a runtime named `kata`, besides the default, in `/etc/docker/daemon.json`:

   ```json
   {
     "runtimes": {
       "kata": {
         "runtimeType": "/opt/kata/runtime-rs/bin/containerd-shim-kata-v2",
         "options": {
           "ConfigPath": "/opt/kata/share/defaults/kata-containers/runtime-rs/configuration-qemu-runtime-rs.toml"
         }
       }
     }
   }
   ```

   Leave `default-runtime` alone. A new runtime needs no restart: `sudo systemctl reload docker` is enough, and running containers
   are not touched.

3. Check it: a container under Kata has the guest's kernel, not the host's.

   ```console
   $ docker run --rm --runtime kata alpine uname -r
   6.18.62
   $ uname -r
   7.0.0-44-generic
   ```

   `egzo system check` lists `kata` among the engine's runtimes.

The name is yours: egzo takes the runtime's name as the engine has it, and does not tell what kind of runtime a name is before an agent
starts. `scripts/ci-engine.sh` does all of this for the `docker-kata` platform of the specs.

## Disks: `disk:`

Under Kata every volume reaches the guest over virtio-fs, which is slow on small files: a `git status` or an `npm install` takes
several times as long. The long form of `runtime:` gives the instance's **home** an ext4 disk image, which the VM mounts as a disk and
uses at its own speed:

```yaml
agents:
  coder:
    runtime: { name: kata, disk: 8GB }
```

The instance's workspaces are directories of that home (`/home/agent/workspace/<name>`), so a
[clone](workspaces.md#clone-mode) and the harness's caches are on the disk, and an agent with three clone-mode workspaces still has
**one** disk of that size, not three. Clone mode is the layout to use under Kata: a worktree, its base and a directory workspace are
shared volumes and stay virtio-fs folders, mounted over the tree of the disk, which works but is the slow path this setting avoids.
The image is sparse, and a disk does not grow. Where the image lives, how it is registered with Kata, and what happens after a host
restart are in [the project file](project-file.md#runtime). On a rootless Kata `disk:` has no effect.

## Docker inside an agent

An agent under Kata can run its own Docker daemon in its guest: the `-docker` variant of a harness image, with `drop_capabilities: false`,
the `cap_add:` and `security_opt:` the daemon needs, and a home disk for its storage. The recipe is in
[images](images.md#docker-inside-an-agent).

## What differs

Found on Kata 4.4.0 (the Rust runtime and QEMU), on Docker.

- **Process limits do not apply in the guest.** `resources.pids` (and egzo's default limit) is set on the VM's cgroup on the host, not
  inside it: with `--pids-limit 200` the guest reported `pids.max` 2380 and ran 401 processes. The spec `test_an_instance_cannot_run_more_processes_than_its_pids_limit` is a strict xfail on `docker-kata`.
- **File watching across agents.** Two agents that share a workspace reach it over virtio-fs, each from its own guest, and inotify in a
  guest sees only that guest's own changes: a dev server or a test runner in watch mode does not see what another agent writes, nor what
  you change from the host. What an agent writes itself is seen. The spec
  `test_an_agent_watching_a_shared_workspace_sees_what_another_agent_writes_there` is a strict xfail on `docker-kata`.
- **Files page.** [The hub's Files page](hub.md#files) reads shared workspaces as on any runtime: its helper runs under the engine's
  default and mounts the volume on the host. An instance's clone does not open, as in [clone mode](workspaces.md#clone-mode) on any
  runtime, and with `disk:` its home is a disk image, which from outside the VM is an empty folder (so is the clone in it, to
  `docker cp`).
- **Memory.** Each agent is a VM, and its RAM is the agent's memory limit: `resources: { memory: 2g }` gives the guest 2 GB (its
  `MemTotal`, and its cgroup's `memory.max`). Without a limit the guest gets Kata's `default_memory` (2048 MB as Kata ships it; set in
  the configuration file named above). QEMU does not give back memory the guest touched: a demo coder agent held 1049 MB on the host,
  against about 500 MB under runc. Size the host for its agents' limits, not their usage. `docker stats` reports the container's usage
  inside the guest, not the VM's footprint on the host; look at the `qemu` processes for that.
- **CPUs.** A guest has Kata's `default_vcpus` (1 as Kata ships it), plus the agent's `resources.cpus` (`cpus: 2` gives it 3), where
  under runc an agent without a limit uses every CPU of the host. A CPU limit needs a memory limit next to it: with `cpus:` and no
  `memory:` the VM does not start (`failed to connect to Vsock`, Kata 4.4.0), so egzo refuses `resources.cpus` without
  `resources.memory` in a template that names a runtime.
- **`tty` cannot name its terminal.** In `egzo exec` and `docker exec -it`, `tty` says `not a tty` though `[ -t 0 ]` is true and the
  pty works; the terminal is `/dev/pts/0` as the host made it, not an entry of the guest's `/dev/pts`. An agent's own session (its
  harness's TUI, `egzo agent attach`) is on a pty made inside the guest, and is not affected.

## In the specs

The `docker-kata` platform of the specs is a Docker host with Kata registered as a runtime named `kata`, besides the default. It is the
one platform that tells the specs something: every agent template the specs write gets `runtime: kata` unless it names a runtime, so
the whole suite runs its agents under Kata, and the specs of `disk:` and of Docker inside an agent run there only. Its CI cell, four shards like
the docker cell's, runs on pull requests, where it is required, and on `main`, where it is experimental ([specs/README.md](../specs/README.md#in-ci)).
