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

egzo's own containers always run under the engine's default.

Kata is tested on rootful Docker, with the Rust runtime and QEMU (Kata 4.5.0). On Podman egzo refuses a template's runtime, Kata
included ([Podman](podman.md#a-templates-runtime)).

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

   ```bash
   sudo tar --zstd -xf kata-static-4.5.0-amd64.tar.zst -C /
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

   ```bash
   docker run --rm --runtime kata alpine uname -r    # the guest's, e.g. 6.18.62
   uname -r                                          # the host's, e.g. 7.0.0-44-generic
   ```

   `egzo system check` lists `kata` among the engine's runtimes.

The name is yours: egzo takes the runtime's name as the engine has it, and does not tell what kind of runtime a name is before an agent
starts.

## Host memory

virtio-fs needs the VM's memory to be shared with the host, so Kata's QEMU keeps **all of a VM's memory in a file on the host's
`/dev/shm`**. That file is as large as the VM's memory and fills as the guest touches pages. Two settings decide whether a host can run its
agents:

1. **`/dev/shm` must hold the memory of every Kata VM that runs at once.** It is a tmpfs, half the host's RAM by default, and that
   silently caps the memory of all Kata VMs together at half the RAM. When it is full, the next page a guest touches cannot be given:
   the VM freezes or dies. Nothing says why: the guest has free memory, its cgroup counts no OOM, the host's kernel logs no OOM (a
   tmpfs is not the OOM killer's). Make it larger, here for VMs of 10 GB in all:

   ```bash
   sudo mount -o remount,size=10G /dev/shm
   ```

   and in `/etc/fstab`, so a restart keeps it: `tmpfs /dev/shm tmpfs defaults,size=10G 0 0`. `/dev/shm` takes RAM only as it fills,
   so its size is a ceiling, not a reservation; the host still needs the RAM, plus about 60 MB a VM for QEMU itself and what its
   virtiofsd holds (it grew to 3.5 GB for a VM that ran for a day of builds).

2. **`reclaim_guest_freed_memory = true`** in Kata's configuration file (the `ConfigPath` above). Without it a VM never gives a page
   back: memory its guest freed stays in `/dev/shm` until the VM stops, so an agent that once ran a large build keeps that much for the
   rest of its life, up to its whole memory. With it, the guest reports the pages it frees (virtio-balloon free page reporting) and
   QEMU returns them to the host. It applies to the VMs that start after the change. Measured on Kata 4.4.0: a guest that took 1.5 GB
   and freed it gave about 1 GB back within a minute; without the setting, one that took 500 MB kept all of it. A VM still settles a
   little above what its guest uses (its page cache, and pages freed in blocks smaller than 2 MB, stay).

`egzo project check` warns before it happens. The engine does not say what runs a runtime, so the check asks each runtime a template
names: a short probe container under it reads its own mounts and devices. Under a runtime whose `/` is virtio-fs (Kata) it reads
`/dev/shm` on the engine's host, and warns when it is smaller than one VM of each such template (a template's `resources.memory`, or
the probe's own memory, which is Kata's `default_memory`); it also warns when the probe's VM has no virtio-balloon that reports free
pages, which is `reclaim_guest_freed_memory` off. Each probe starts a VM, a few seconds. Every further instance of a template takes
its memory again: size `/dev/shm` for the agents you run at once, not for the templates.

What a VM holds is QEMU's `RssShmem` on the host, not what `docker stats` (or the hub) says, which is the guest's own use:

```bash
for p in $(pgrep -f qemu-system-x86_64); do echo "$p $(grep RssShmem /proc/$p/status)"; done
df -h /dev/shm
```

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
The rest of the guest's filesystem, `/` but for [`/tmp` and `/var/tmp`](#tmp-and-vartmp), stays a virtio-fs folder: a build that
writes elsewhere there (a cache set to a path outside the home) takes the slow path, and the guest's copy of every file it writes counts
against the VM's memory. Point such directories into the home with the tool's own cache setting.
The image is sparse, so a generous size costs only what is used. A disk does not grow: make it large enough for the home and every clone in it.

How it works, and what it means when you touch the volumes yourself:

- The image lives in the project volume `<project>_disks`, one `<project>_<instance>-home.img` per instance, and Kata finds it through its
  registration, `/run/kata-containers/shared/direct-volumes/<key>/mountInfo.json` on the host (the key is the home volume's mountpoint
  in URL-safe base64). `agent spawn` makes both, with a short-lived helper that has no access but the Docker socket, the disks volume
  and that folder. On a rootless Kata the folder is elsewhere, and egzo does not write it: `disk:` has no effect there.
- egzo cannot tell Kata from the engine before an agent starts, so it always makes the disk, which another runtime ignores. Once the
  agent runs, egzo reads the agent's own mounts: under a runtime that is not Kata it says `disk: had no effect` and deletes the image,
  and the home is an ordinary folder. A home that was already a disk (an instance kept for `agent spawn --reuse`) keeps its image:
  only Kata sees its files.
- `/run` is emptied when the host restarts. `egzo project up`, `egzo start` and `egzo restart`, and a start from the hub, write the
  missing registrations again before an agent starts; an agent started any other way after a restart sees an empty home.
- A disk is mounted by one container at a time (two VMs writing one ext4 image would corrupt it): `agent spawn --reuse` refuses a disk
  volume another container mounts, and names it. From outside the VM a disk volume is an empty folder: `docker cp` and a container
  that mounts the volume do not see its files.
- `agent rm` and `project down` delete the image with the home; `project down` removes `<project>_disks` once it holds no image.
  Deleting a disk volume yourself (`docker volume rm`) leaves its image and registration: the next spawn that makes a volume of that
  name replaces them. To delete them, see [Leftover disks](#leftover-disks).

### Leftover disks

An image can outlive its agent: the home volume was deleted by hand, or the volumes were restored from a backup on another machine
without the containers and networks. `egzo agent ls --removed` lists them for a project, with the space each takes and the home volume if
there is one. `egzo agent rm` knows an instance by its container or its network, and with both gone it says there is no such instance;
`egzo project down` deletes only the images whose home volume it removes.

If `egzo ps` lists the agent, `egzo agent rm NAME` deletes its home and its image. For the others, use `egzo agent ls --removed` in the
project's directory. Without the project file, or for every project of the engine at once, list the images yourself, with whether the
home volume exists and whether a container uses it:

```bash
for d in $(docker volume ls -q --filter name=_disks); do
  docker run --rm -v "$d":/d:ro alpine sh -c 'cd /d && du -h *.img' |
  while read -r size img; do
    home=${img%.img}
    docker volume inspect "$home" >/dev/null 2>&1 && vol=yes || vol=no
    [ -n "$(docker ps -aq --filter volume="$home")" ] && used=yes || used=no
    echo "$d $img size=$size home_volume=$vol container=$used"
  done
done
```

An image is the agent's whole home, with its clones and whatever it did not push. While the home volume exists, `egzo agent spawn
TEMPLATE NAME` with the agent's old name takes the home back, disk included (add `--reuse` if it had a worktree). To delete one that no
container uses, delete its home volume if there is one, then the image:

```bash
docker volume rm myproj_coder-1-home
docker run --rm -v myproj_disks:/d alpine rm /d/myproj_coder-1-home.img
```

## `/tmp` and `/var/tmp`

What the image does not put on a disk, its root file system included, reaches the guest over virtio-fs: slow on small files, and
backed by the VM's memory file in the host's `/dev/shm`. A build that wrote its temporary files there (`go test`, a compiler, a
package manager) would be slow, and could fill `/dev/shm` until the VM freezes. Every agent has `/tmp` and `/var/tmp` in a tmpfs
([the project file](project-file.md#tmp-and-vartmp)), which under Kata is the guest's own memory: half of the agent's
`resources.memory`, or of Kata's `default_memory` without one. Like all of the guest's memory, what it holds is in the VM's file in
`/dev/shm` ([Host memory](#host-memory)), within the VM's size and not on top of it. A build that needs more temporary space can point
`TMPDIR` to a directory of the home that exists.

## Docker inside an agent

An agent under Kata can run its own Docker daemon in its guest, with the `-docker` variant of a harness image: the recipe is in
[images](images.md#docker-inside-an-agent).

## What differs

Found on Kata 4.4.0 (the Rust runtime and QEMU), on Docker.

- **Process limits do not apply in the guest.** `resources.pids` (and egzo's default limit) is set on the VM's cgroup on the host, not
  inside it: with `--pids-limit 200` the guest reported `pids.max` 2380 and ran 401 processes.
- **File watching across agents.** Two agents that share a workspace reach it over virtio-fs, each from its own guest, and inotify in a
  guest sees only that guest's own changes: a dev server or a test runner in watch mode does not see what another agent writes, nor what
  you change from the host. What an agent writes itself is seen.
- **Files page.** [The hub's Files page](hub.md#files) reads shared workspaces as on any runtime: its helper runs under the engine's
  default and mounts the volume on the host. An instance's clone does not open, as in [clone mode](workspaces.md#clone-mode) on any
  runtime, and with `disk:` its home is a disk image, which from outside the VM is an empty folder (so is the clone in it, to
  `docker cp`).
- **Memory.** Each agent is a VM, and its RAM is the agent's memory limit: `resources: { memory: 2g }` gives the guest 2 GB (its
  `MemTotal`, and its cgroup's `memory.max`). Without a limit the guest gets Kata's `default_memory` (2048 MB as Kata ships it; set in
  the configuration file named above). Unless Kata reclaims what guests free, QEMU does not give back memory the guest touched: a demo
  coder agent held 1049 MB on the host, against about 500 MB under runc. Size the host, and its `/dev/shm`, for its agents' limits, not
  their usage ([host memory](#host-memory)). `docker stats` reports the container's usage inside the guest, not the VM's footprint on
  the host; look at the `qemu` processes for that.
- **CPUs.** A guest has Kata's `default_vcpus` (1 as Kata ships it), plus the agent's `resources.cpus` (`cpus: 2` gives it 3), where
  under runc an agent without a limit uses every CPU of the host. A CPU limit needs a memory limit next to it: with `cpus:` and no
  `memory:` the VM does not start (`failed to connect to Vsock`, Kata 4.4.0), so egzo refuses `resources.cpus` without
  `resources.memory` in a template or job template that names a runtime.
- **`tty` cannot name its terminal.** In `egzo exec` and `docker exec -it`, `tty` says `not a tty` though `[ -t 0 ]` is true and the
  pty works; the terminal is `/dev/pts/0` as the host made it, not an entry of the guest's `/dev/pts`. An agent's own session (its
  harness's TUI, `egzo agent attach`) is on a pty made inside the guest, and is not affected.
