# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""What an instance is made of: one container on an internal network of its own, joined only by the control sidecar and the proxy;
who it runs as and what it may do; its limits; and the workspace volumes it mounts.

One project is up for the whole module (`sandbox`), with templates for each kind of agent these specs need, and every spec starts
from no instance. What goes in and out of a git workspace is in the workspace specs."""

import os
import time

import pytest

from conftest import LABEL_PREFIX
from support import custom, spec


@pytest.fixture(scope="module")
def sandbox(shared_project, engine):
    image = engine.agent_image()
    (shared_project.root / "prompt.md").write_text("be brief\n")
    shared_project.up(spec(
        workspaces={"data": {}, "scratch": {}, "docs": {}},
        agents={
            "coder": custom(image, workspaces=["data"], prompt="./prompt.md"),
            "reviewer": custom(image, workspaces=["data"]),
            "solo": custom(image, workspaces=["scratch"]),
            "reader": custom(image, workspaces=["docs:ro"]),
            "limited": custom(image, resources={"cpus": 1, "memory": "256m"}),
            "small": custom(image, resources={"pids": 64, "memory": "256m"}),
            "plain": custom(image),
        },
    ))
    return shared_project


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox):
    sandbox.retire()
    yield


def run_in(engine, project, name, *command):
    return engine.exec(engine.instance(project.name, name).name, *command)


@pytest.mark.smoke
def test_each_instance_has_a_network_of_its_own_and_cannot_reach_the_internet_or_another_instance(sandbox, engine):
    p = sandbox
    coder, reviewer = p.spawn("coder"), p.spawn("reviewer")
    container = engine.instance(p.name, coder)
    assert set(container.raw["NetworkSettings"]["Networks"]) == {f"{p.name}_{coder}"}
    for name in (coder, reviewer):
        raw = next(r for r in engine.resources(p.name) if r.kind == "network" and r.name == f"{p.name}_{name}").raw
        assert raw.get("Internal", raw.get("internal")) is True, name

    assert run_in(engine, p, coder, "wget", "-T", "3", "-q", "-O", "/dev/null", "http://1.1.1.1/").returncode != 0
    assert run_in(engine, p, coder, "wget", "-T", "3", "-q", "-O", "/dev/null", "http://example.com/").returncode != 0

    control = next(r for r in engine.containers(p.name) if r.labels.get(f"{LABEL_PREFIX}service") == "control")
    resolved = run_in(engine, p, coder, "getent", "hosts", "control")
    assert resolved.returncode == 0, resolved.stderr
    assert resolved.stdout.split()[0] == control.raw["NetworkSettings"]["Networks"][f"{p.name}_{coder}"]["IPAddress"]

    reviewer_ip = engine.instance(p.name, reviewer).raw["NetworkSettings"]["Networks"][f"{p.name}_{reviewer}"]["IPAddress"]
    assert engine.exec(engine.instance(p.name, reviewer).name, "nc", "-l", "-p", "8080", "-e", "/bin/echo", detach=True).returncode == 0
    # the listener works from its own container, so a failure from the coder is isolation
    assert run_in(engine, p, reviewer, "nc", "-w", "3", reviewer_ip, "8080").returncode == 0
    assert run_in(engine, p, coder, "nc", "-w", "3", reviewer_ip, "8080").returncode != 0


def test_an_instance_finds_control_and_the_proxy_in_its_etc_hosts_at_addresses_they_keep_when_up_recreates_them(sandbox, engine):
    """A microVM runtime's guest cannot reach the engine's resolver, so every agent finds its sidecars in /etc/hosts, at fixed
    addresses at the top of its network's subnet: sidecars recreated in another order would otherwise swap the engine's."""
    p = sandbox
    plain = p.spawn("plain")
    network = f"{p.name}_{plain}"

    def sidecars():
        return {
            r.labels[f"{LABEL_PREFIX}kind"]: (r.raw["Id"], r.raw["NetworkSettings"]["Networks"][network]["IPAddress"])
            for r in engine.containers(p.name) if r.labels.get(f"{LABEL_PREFIX}kind") in ("control", "proxy")
        }

    before = sidecars()
    entries = {tuple(line.split()) for line in run_in(engine, p, plain, "cat", "/etc/hosts").stdout.splitlines()}
    for kind, (_, address) in before.items():
        assert (address, kind) in entries, f"{kind} at {address} in /etc/hosts: {sorted(entries)}"

    p.ok("project up --recreate", timeout=300)
    after = sidecars()
    assert after.keys() == before.keys() == {"control", "proxy"}
    for kind in after:
        assert after[kind][0] != before[kind][0], f"{kind} was recreated"
        assert after[kind][1] == before[kind][1], f"{kind} kept its address"
    for host, port in (("control", 7777), ("proxy", 3128)):
        reached = run_in(engine, p, plain, "nc", "-z", "-w", "3", host, str(port))
        assert reached.returncode == 0, f"{host}:{port} from the agent after up recreated the sidecars"


def test_the_user_an_instance_runs_as_has_a_passwd_entry_and_a_group_so_that_programs_find_who_they_are(sandbox, engine):
    p = sandbox
    coder = p.spawn("coder")
    uid = run_in(engine, p, coder, "id", "-u").stdout.strip()
    gid = run_in(engine, p, coder, "id", "-g").stdout.strip()

    entry = run_in(engine, p, coder, "getent", "passwd", uid)
    assert entry.returncode == 0, "the image does not know the uid and egzo did not add it"
    name, _, entry_uid, entry_gid, _, home, shell = entry.stdout.strip().split(":")
    assert (entry_uid, entry_gid) == (uid, gid) and name and shell
    assert run_in(engine, p, coder, "id", "-un").stdout.strip() == name, "whoami, ssh and git find the user's name"
    assert run_in(engine, p, coder, "getent", "group", gid).returncode == 0, "the gid has a group"
    assert run_in(engine, p, coder, "sh", "-c", f'[ "$(cd ~ && pwd)" = "{home}" ]').returncode == 0, "~ is the home the entry names"


@pytest.mark.smoke
def test_an_instance_runs_unprivileged_as_the_invoking_user_with_limits_and_binds_nothing_from_the_host(sandbox, engine):
    p = sandbox
    coder, small, limited, solo = p.spawn("coder"), p.spawn("small"), p.spawn("limited"), p.spawn("solo")

    assert run_in(engine, p, coder, "sh", "-c", "echo $(id -u):$(id -g)").stdout.strip() == f"{engine.uid}:{engine.gid}"
    status = run_in(engine, p, coder, "grep", "-E", "CapEff|NoNewPrivs", "/proc/self/status").stdout
    assert "CapEff:\t0000000000000000" in status and "NoNewPrivs:\t1" in status

    mounts = engine.instance(p.name, coder).raw["Mounts"]
    assert mounts and all(m["Type"] in ("volume", "tmpfs") for m in mounts), [(m["Type"], m["Destination"]) for m in mounts]

    default = engine.instance(p.name, coder).raw["HostConfig"]
    assert default["PidsLimit"] and 0 < default["PidsLimit"] <= 100000, "an agent cannot fork without limit"
    host = engine.instance(p.name, small).raw["HostConfig"]
    assert host["PidsLimit"] == 64 and host["Memory"] == host["MemorySwap"] > 0, "swap must not double a memory limit"
    host = engine.instance(p.name, limited).raw["HostConfig"]
    assert host["Memory"] == 256 * 1024 * 1024 and host.get("NanoCpus", host.get("NanoCPUs")) == 1_000_000_000

    assert run_in(engine, p, solo, "pwd").stdout.strip() == "/home/agent/workspace/scratch", "a single workspace is the working directory"
    assert engine.instance(p.name, solo).labels[f"{LABEL_PREFIX}agent.workspaces"] == "scratch"

    for service in ("control", "proxy"):  # the sidecars: unprivileged, limited, and still working
        sidecar = next(r for r in engine.containers(p.name) if r.labels.get(f"{LABEL_PREFIX}service") == service)
        user = sidecar.raw["Config"]["User"]
        assert user and user.split(":")[0] not in ("0", "root"), f"{service} runs as {user!r}"
        host = sidecar.raw["HostConfig"]
        assert host["Memory"] > 0 and host["PidsLimit"] and host["PidsLimit"] > 0, f"{service} is not limited"
        dropped = set(host["CapDrop"])  # Podman lists the default capabilities it drops instead of ALL
        assert host["ReadonlyRootfs"] and ("ALL" in dropped or {"CAP_CHOWN", "CAP_KILL", "CAP_NET_BIND_SERVICE"} <= dropped)
    p.ok("proxy log")
    p.ok("events")
    p.up()  # a second `up` on existing volumes
    p.spawn("coder")  # and another instance, whose token comes from the same control volume


def mounted(engine, project, name, target):
    """The file system type of target in the instance, when it is a mount point of its own; None when it is in its parent."""
    info = run_in(engine, project, name, "cat", "/proc/self/mountinfo").stdout
    for line in info.splitlines():
        before, _, after = line.partition(" - ")
        fields = before.split()
        if len(fields) > 4 and fields[4] == target:
            return after.split()[0]
    return None


def test_every_instance_has_tmp_and_var_tmp_in_a_tmpfs_of_half_its_memory_limit_that_it_writes_and_runs_programs_from(sandbox, engine):
    """The same on every runtime. Under Kata a root file system reaches the VM over virtio-fs, slow on a build's small files and
    kept in the host's /dev/shm, which a build in /tmp can fill until the VM freezes; a tmpfs is the agent's own memory. With a
    memory limit it holds half of it; without one, the kernel sizes it (half the memory of the host, or of the guest)."""
    p = sandbox
    plain, limited = p.spawn("plain"), p.spawn("limited")
    for name in (plain, limited):
        for target in ("/tmp", "/var/tmp"):
            assert mounted(engine, p, name, target) == "tmpfs", f"{name} {target}"
            done = run_in(engine, p, name, "sh", "-c",
                          f"f=$(mktemp -p {target}) && printf '#!/bin/sh\\necho ran\\n' > $f && chmod +x $f && $f && stat -c %a {target}")
            assert done.returncode == 0, done.stderr
            assert done.stdout.split() == ["ran", "1777"], done.stdout
    for target in ("/tmp", "/var/tmp"):
        size = run_in(engine, p, limited, "sh", "-c", f"df -k {target} | awk 'NR==2 {{print $2}}'").stdout.strip()
        assert size == str(128 * 1024), f"{target} of a 256m agent is {size} kB"


# Forks children that sleep until it has as many as it can (up to 200), prints how many, and kills them.
FORK_ALL = """
import os, signal, time
children = []
try:
    for _ in range(200):
        pid = os.fork()
        if pid == 0:
            time.sleep(60)
            os._exit(0)
        children.append(pid)
except OSError:
    pass
print(len(children))
for pid in children:
    os.kill(pid, signal.SIGKILL)
    os.waitpid(pid, 0)
"""


def test_an_instance_cannot_run_more_processes_than_its_pids_limit(sandbox, engine, request):
    if engine.kata:
        # the engine sets the limit on the VM's cgroup on the host, not in the guest (pids.max 2380 there with --pids-limit 200)
        request.applymarker(pytest.mark.xfail(strict=True, reason="under Kata the pids limit applies to the VM on the host, not in its guest"))
    if engine.gvisor:
        # the limit also counts the sentry's host stub processes: reaching it panics the sentry ("failed to get clone") (egzo #360)
        request.applymarker(pytest.mark.xfail(strict=True, reason="under gVisor reaching the pids limit kills the agent instead of failing the fork"))
    p = sandbox
    small = p.spawn("small")
    forked = run_in(engine, p, small, "python3", "-c", FORK_ALL)
    assert forked.returncode == 0, forked.stderr
    assert int(forked.stdout.strip()) < 64, f"small has pids: 64 and forked {forked.stdout.strip()} children"


def test_an_agent_watching_a_shared_workspace_sees_what_another_agent_writes_there(sandbox, engine, request):
    """Tools that watch files (a dev server, a test runner in watch mode) see what another agent changes in a shared workspace."""
    if engine.kata:
        # each guest reaches the volume over virtio-fs, and inotify in a guest sees only that guest's own changes
        request.applymarker(pytest.mark.xfail(strict=True, reason="under Kata inotify sees only its own guest's changes to a shared volume"))
    if engine.gvisor:
        # each agent is its own sandbox, and inotify does not see another sandbox's writes to a shared volume (egzo #361, gVisor's
        # containerd configuration docs)
        request.applymarker(pytest.mark.xfail(strict=True, reason="under gVisor inotify sees only its own sandbox's changes to a shared volume"))
    p = sandbox
    coder, reviewer = p.spawn("coder"), p.spawn("reviewer")
    watcher = engine.instance(p.name, reviewer).name
    assert engine.exec(watcher, "sh", "-c", "inotifyd - /home/agent/workspace/data:nw > /tmp/events 2>&1", detach=True).returncode == 0

    def seen(name):
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            if name in run_in(engine, p, reviewer, "cat", "/tmp/events").stdout:
                return True
            time.sleep(0.5)
        return False

    assert run_in(engine, p, reviewer, "sh", "-c", "echo mine > /home/agent/workspace/data/from-reviewer").returncode == 0
    assert seen("from-reviewer"), "the watcher sees its own agent's writes"
    assert run_in(engine, p, coder, "sh", "-c", "echo theirs > /home/agent/workspace/data/from-coder").returncode == 0
    assert seen("from-coder"), "and the other agent's: " + run_in(engine, p, reviewer, "cat", "/tmp/events").stdout


def test_workspaces_are_volumes_that_instances_share_and_write_as_the_invoking_user(sandbox, engine):
    p = sandbox
    volume = [r for r in engine.resources(p.name) if r.name == p.volume("scratch")]
    assert [(r.kind, r.labels[f"{LABEL_PREFIX}kind"], r.labels[f"{LABEL_PREFIX}service"]) for r in volume] == [("volume", "workspace", "scratch")]
    assert f"{LABEL_PREFIX}instance" not in volume[0].labels, "a directory workspace belongs to the project, not to an instance"
    assert not (p.root / "workspaces").exists(), "nothing is made in the project directory"

    coder, reviewer = p.spawn("coder"), p.spawn("reviewer")
    # looked at from the agent: Podman gives a volume to whichever container mounts it, so a helper container would only see itself
    assert run_in(engine, p, coder, "stat", "-c", "%u:%g", "/home/agent/workspace/data").stdout.strip() == f"{engine.uid}:{engine.gid}"
    assert run_in(engine, p, coder, "sh", "-c", "echo one > /home/agent/workspace/data/a").returncode == 0
    both = run_in(engine, p, reviewer, "sh", "-c", "echo two >> /home/agent/workspace/data/a && cat /home/agent/workspace/data/a")
    assert both.stdout.split() == ["one", "two"], "two agents share a declared workspace, both writable"
    owner = engine.in_volumes({p.volume("data"): "/w"}, "stat -c %u /w/a")
    assert owner.stdout.strip() == str(engine.uid)
    if engine.rootless:
        # root in the container is the invoking user on the host, so what the agent wrote is theirs there, not a subordinate uid's
        # (docs/podman.md, "Who owns an agent's files"). Only a rootless engine's volumes are where the invoking user can look.
        where = engine.run("volume", "inspect", "--format", "{{.Mountpoint}}", p.volume("data")).stdout.strip()
        written = os.stat(os.path.join(where, "a"))
        assert (written.st_uid, written.st_gid) == (os.getuid(), os.getgid())

    # removing or stopping an instance leaves the workspace
    p.ok("agent stop", coder)
    p.ok("agent start", coder)
    assert run_in(engine, p, coder, "cat", "/home/agent/workspace/data/a").stdout.split() == ["one", "two"], "start gives a stopped agent its workspace back"
    p.ok("agent rm --force", coder, reviewer)
    assert engine.volume_exists(p.volume("data")), "rm never deletes a directory workspace"
    assert run_in(engine, p, p.spawn("coder"), "cat", "/home/agent/workspace/data/a").stdout.split() == ["one", "two"]


def test_a_read_only_workspace_cannot_be_written_by_the_agent(sandbox, engine):
    p = sandbox
    seeded = engine.in_volumes({p.volume("docs"): "/w"}, "printf 'from the host' > /w/readme.txt && chmod a+r /w/readme.txt")
    assert seeded.returncode == 0, seeded.stderr
    reader = p.spawn("reader")
    assert run_in(engine, p, reader, "cat", "/home/agent/workspace/docs/readme.txt").stdout.strip() == "from the host"
    assert run_in(engine, p, reader, "touch", "/home/agent/workspace/docs/new-file").returncode != 0


def test_a_directory_workspace_survives_down_and_a_new_up_finds_it_and_egzo_leaves_nothing_in_the_project_directory(live_project, engine, agent_image):
    (live_project.root / "prompt.md").write_text("be brief\n")
    document = spec(workspaces={"scratch": {}}, agents={"coder": custom(agent_image, workspaces=["scratch"], prompt="./prompt.md")})
    live_project.write(document)
    before = live_project.left_in_directory()
    live_project.up()
    name = live_project.spawn("coder")
    assert engine.exec(engine.instance(live_project.name, name).name, "sh", "-c", "echo kept > /home/agent/workspace/scratch/note").returncode == 0
    down = live_project.ok("project down --force")
    assert "scratch" in down.stdout, "down says which workspaces it keeps"
    assert sorted(r.name for r in engine.resources(live_project.name)) == sorted([live_project.volume("scratch"), live_project.home_volume(name)])
    live_project.up()
    name = live_project.spawn("coder")
    assert engine.exec(engine.instance(live_project.name, name).name, "cat", "/home/agent/workspace/scratch/note").stdout == "kept\n"
    live_project.ok("project down --force --volumes")
    assert engine.resources(live_project.name) == [], "--volumes deletes the workspace too"
    assert live_project.left_in_directory() == before


@pytest.mark.smoke
def test_agents_run_under_the_engines_default_runtime_which_is_gvisor_or_sysbox_only_on_their_platform(sandbox, engine):
    """An agent whose template names no runtime runs under whatever the engine's default is. Proved from inside the agent."""
    p = sandbox
    plain = p.spawn("plain")
    # gVisor's kernel is its own (4.19.0-gvisor), not the host's; its kernel log is no proof: since gVisor release-20261123.1
    # an agent, which has no capabilities, may not read it (scripts/ci-engine.sh checks the same way)
    version = run_in(engine, p, plain, "cat", "/proc/version").stdout.lower()
    assert ("gvisor" in version) == engine.gvisor, version
    # sysbox puts every container in a user namespace, so the ids the agent sees are mapped, not the host's: its uid
    # is not the host's uid even were it root (docs/sysbox.md). A rootless engine maps ids the same way.
    mapping = run_in(engine, p, plain, "cat", "/proc/self/uid_map").stdout.splitlines()
    first = mapping[0].split() if mapping else []
    mapped = len(first) == 3 and first[1] != "0"
    assert mapped == (engine.sysbox or engine.rootless), "/proc/self/uid_map:\n" + "\n".join(mapping)
