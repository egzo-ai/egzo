# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Disk images for an instance's own volumes (`runtime: {name: kata, disk: 8GB}`). Under Kata every volume reaches the guest over
virtio-fs, slow on small files; with disk:, an instance's home and its clones are each an ext4 image of that size, which Kata attaches
to the VM as a disk of its own. Shared volumes (directory workspaces, the base, the CA) stay as they are.

    <project>_disks                                             the images, <volume>.img each
    /run/kata-containers/shared/direct-volumes/<key>/mountInfo.json   Kata's registration of a volume, keyed by its mountpoint

egzo cannot tell Kata from the engine before an agent starts, so it always makes the image and its registration, which another runtime
ignores; once the agent runs, it reads the agent's own mounts, and under a runtime that is not Kata it says disk: had no effect and
deletes the image.

The Kata specs need a platform with a Kata runtime (docker-kata, which names it); elsewhere they are strict xfails. The spec of a runtime
that is not Kata runs everywhere."""

import base64
import contextlib
import subprocess
import time

import pytest

from support import agent, spec

REPO = "https://github.com/octocat/Hello-World.git"
REGISTRY = "/run/kata-containers/shared/direct-volumes"
NO_EFFECT = "disk: had no effect"
OWNED = '[ "$(stat -c %u {0})" = "$(id -u)" ]'  # a shell test that the agent owns a path


@pytest.fixture(scope="module")
def project(shared_project):
    return shared_project


@pytest.fixture(autouse=True)
def retire_after(project):
    """Every spec writes its file and starts from no instance; it leaves none, nor a kept clone, whose image and registration on the host
    go with it. A spec that does not apply to the platform skips before it writes one: there is nothing to retire."""
    yield
    if (project.root / "egzo.yaml").exists():
        project.retire()


@pytest.fixture
def kata(request, engine):
    """The Kata runtime the platform names; on a platform without one, the spec is a strict xfail."""
    if not engine.kata:
        request.applymarker(pytest.mark.xfail(strict=True, reason="this platform has no Kata runtime (docker-kata)"))
    return engine.kata_runtime()


def document(image, runtime, **extra):
    """A harness with a home (claude-code), on the given image, under runtime."""
    return spec(agents={"coder": agent(harness="claude-code", image=image, runtime=runtime, **extra)})


def kata_document(image, runtime):
    return spec(
        egress={"default": {"allow": ["github.com"]}},
        workspaces={"repo": {"git": {"url": REPO, "layout": "clone"}}, "data": {}},
        agents={"coder": agent(harness="claude-code", image=image, runtime=runtime, workspaces=["repo", "data"], env={"FAKE_TUI": "cat"})},
    )


def mountpoint(engine, volume):
    return engine.run("volume", "inspect", "-f", "{{.Mountpoint}}", volume).stdout.strip()


def key(path):
    return base64.urlsafe_b64encode(path.encode()).decode()


def registered(engine, volume):
    """Whether Kata's registration of a volume is on the host, as a container that mounts the folder sees it."""
    folder = f"/registry/{key(mountpoint(engine, volume))}"
    found = engine.run("run", "--rm", "-v", f"{REGISTRY}:/registry:ro", "--entrypoint", "sh", engine.agent_image(), "-c", f"test -f {folder}/mountInfo.json")
    return found.returncode == 0


def images(engine, project):
    """The images in the project's disks volume (none when it does not exist)."""
    disks = f"{project.name}_disks"
    if not engine.volume_exists(disks):
        return []
    listed = engine.in_volumes({disks: "/disks"}, "ls /disks", read_only=True)
    assert listed.returncode == 0, listed.stderr
    return sorted(listed.stdout.split())


def unregister(engine, *volumes):
    """Delete Kata's registrations of volumes, as a restart of the host does (/run is a tmpfs)."""
    folders = " ".join(f"/registry/{key(mountpoint(engine, volume))}" for volume in volumes)
    removed = engine.run("run", "--rm", "-v", f"{REGISTRY}:/registry", "--entrypoint", "sh", engine.agent_image(), "-c", f"rm -rf {folders}")
    assert removed.returncode == 0, removed.stderr


@contextlib.contextmanager
def host_state_on_failure(engine, project):
    """On a failure, notes the state of the host: the project's containers, the Kata runtime's processes, the disk images and
    the registrations. Each part has its own time limit and is best-effort, so a part that fails never hides the failure."""
    try:
        yield
    except BaseException as failure:
        def part(title, read):
            try:
                return f"{title}:\n{read()}"
            except Exception as error:  # noqa: BLE001 - a diagnostic must not replace the failure it explains
                return f"{title}: (unreadable: {error!r})"

        def engine_output(*args):
            done = engine.run(*args, timeout=30)
            return done.stdout + done.stderr

        def host(command):
            return subprocess.run(command, shell=True, capture_output=True, text=True, errors="replace", timeout=30).stdout

        failure.add_note("\n".join([
            part("containers", lambda: engine_output("ps", "-a", "--filter", f"label=ai.egzo.project={project.name}", "--format",
                                                       "{{.Names}} {{.State}} {{.Status}} kind={{.Label \"ai.egzo.kind\"}}")),
            part("their runtime and state", lambda: engine_output("inspect", "-f", "{{.Name}} {{.HostConfig.Runtime}} {{json .State}}",
                                                                    *engine_output("ps", "-aq", "--filter", f"label=ai.egzo.project={project.name}").split())),
            part("Kata processes (shim, VMM, virtiofsd)", lambda: host("ps -eo pid,etime,stat,args | grep -E '[c]ontainerd-shim-kata|[q]emu-system|[v]irtiofsd|[c]loud-hypervisor'")),
            part("disk images", lambda: images(engine, project)),
            part("registrations", lambda: engine_output("run", "--rm", "-v", f"{REGISTRY}:/registry:ro", "--entrypoint", "sh", engine.agent_image(),
                                                         "-c", "ls -la /registry; cat /registry/*/mountInfo.json")),
        ]))
        raise


def in_agent(engine, project, name, command):
    return engine.exec(engine.instance(project.name, name).name, "sh", "-c", command)


def mount(engine, project, name, target):
    """The mountinfo line of target in the agent: (root, fstype), or None."""
    info = in_agent(engine, project, name, "cat /proc/self/mountinfo").stdout
    for line in info.splitlines():
        before, _, after = line.partition(" - ")
        fields = before.split()
        if len(fields) > 4 and fields[4] == target:
            return fields[3], after.split()[0]
    return None


def on_disk(engine, project, name, target):
    return mount(engine, project, name, target) == ("/", "ext4")


def cloned(engine, project, name):
    deadline = time.time() + 180
    while time.time() < deadline:
        if in_agent(engine, project, name, "cd /workspace/repo && git rev-parse --verify -q HEAD >/dev/null").returncode == 0:
            return
        time.sleep(1)
    pytest.fail(f"{name} has no clone after 3 minutes:\n{engine.run('logs', engine.instance(project.name, name).name).stderr[-3000:]}")


def test_disk_under_a_runtime_that_is_not_kata_has_no_effect_and_leaves_no_image(project, engine):
    if engine.cli == "podman":
        pytest.skip("egzo refuses a template's runtime on Podman (#353)")
    p = project
    p.write(document(engine.agent_image(), {"name": engine.named_runtime(), "disk": "1GB"}))
    p.up()
    home = f"{p.name}_plain-home"
    spawned = p.sh("agent spawn coder plain", timeout=300)
    assert spawned.returncode == 0, spawned.stderr
    assert NO_EFFECT in spawned.stderr, "egzo says the disk did nothing:\n" + spawned.stderr
    assert in_agent(engine, p, "plain", f"touch ~/works && {OWNED.format('~')}").returncode == 0, "the agent has its home, a folder of its own"
    assert not on_disk(engine, p, "plain", "/home/agent")
    assert f"{home}.img" not in images(engine, p), "the image made for nothing is deleted"
    assert not registered(engine, home), "and so is its registration"


def test_an_instances_home_and_clone_are_disks_of_its_own_and_shared_volumes_are_not(project, engine, kata, session_image, github):
    p = project
    p.write(kata_document(session_image, {"name": kata, "disk": "2GB"}))
    p.up()
    spawned = p.sh("agent spawn coder disky", timeout=300)
    assert spawned.returncode == 0, spawned.stderr
    assert NO_EFFECT not in spawned.stderr, spawned.stderr
    cloned(engine, p, "disky")
    home, clone = f"{p.name}_disky-home", f"{p.name}_ws.repo.clone.disky"

    assert on_disk(engine, p, "disky", "/home/agent"), mount(engine, p, "disky", "/home/agent")
    assert on_disk(engine, p, "disky", "/workspace/repo"), mount(engine, p, "disky", "/workspace/repo")
    for shared in ("/workspace/data", "/etc/egzo/ca", "/workspace/repo/.base"):
        assert mount(engine, p, "disky", shared) is not None and not on_disk(engine, p, "disky", shared), f"{shared} is shared, not a disk"
    assert in_agent(engine, p, "disky", f"{OWNED.format('~')} && {OWNED.format('/workspace/repo')}").returncode == 0, "both are the agent's own"
    assert images(engine, p) == sorted([f"{home}.img", f"{clone}.img"])
    assert registered(engine, home) and registered(engine, clone)
    assert in_agent(engine, p, "disky", "echo kept > ~/note && echo kept > /workspace/repo/note").returncode == 0

    p.ok("stop", "disky")
    p.ok("start", "disky", timeout=300)
    assert in_agent(engine, p, "disky", "cat ~/note /workspace/repo/note").stdout.split() == ["kept", "kept"], "a new VM finds the files"
    assert on_disk(engine, p, "disky", "/home/agent") and on_disk(engine, p, "disky", "/workspace/repo")

    p.ok("agent rm --force", "disky")
    assert images(engine, p) == [f"{clone}.img"], "the home goes with its image; the kept clone keeps its"
    assert not registered(engine, home) and registered(engine, clone)

    assert p.sh("agent spawn coder disky --reuse", timeout=300).returncode == 0
    assert in_agent(engine, p, "disky", "cat /workspace/repo/note").stdout.strip() == "kept", "the clone survives the instance"
    assert on_disk(engine, p, "disky", "/workspace/repo")

    p.ok("agent rm --force --worktrees", "disky")
    assert images(engine, p) == [] and not registered(engine, clone)


def test_a_disk_volume_is_never_mounted_in_two_containers(project, engine, kata, session_image, github):
    p = project
    p.write(kata_document(session_image, {"name": kata, "disk": "2GB"}))
    p.up()
    assert p.sh("agent spawn coder twice", timeout=300).returncode == 0
    cloned(engine, p, "twice")
    assert in_agent(engine, p, "twice", "echo kept > /workspace/repo/note").returncode == 0
    home, clone = f"{p.name}_twice-home", f"{p.name}_ws.repo.clone.twice"
    other = f"{p.name}-intruder"  # a container of the default runtime: it sees the empty folder of the volume
    started = engine.run("run", "-d", "--name", other, "-v", f"{clone}:/x", engine.agent_image())
    assert started.returncode == 0, started.stderr
    try:
        assert p.sh("agent rm --force --worktrees", "twice").returncode != 0, "the clone is mounted, and is not removed"
        left = images(engine, p)
        assert engine.volume_exists(clone) and f"{clone}.img" in left and registered(engine, clone), "the clone's files stay in its image"
        assert (f"{home}.img" in left) == engine.volume_exists(home), "an image goes exactly when its volume did"
        refused = p.sh("agent spawn coder twice --reuse", timeout=300)
        assert refused.returncode != 0 and other in refused.stderr and clone in refused.stderr, refused.stderr
        assert engine.instance(p.name, "twice") is None
    finally:
        engine.run("rm", "-f", other)
    assert p.sh("agent spawn coder twice --reuse", timeout=300).returncode == 0, "once it is the only one, the agent gets its disk"
    assert on_disk(engine, p, "twice", "/workspace/repo")
    assert in_agent(engine, p, "twice", "cat /workspace/repo/note").stdout.strip() == "kept"


def test_up_and_start_write_the_registrations_again_after_the_host_restarts(project, engine, kata):
    p = project
    with host_state_on_failure(engine, p):
        p.write(document(engine.agent_image(), {"name": kata, "disk": "1GB"}))
        p.up()
        assert p.sh("agent spawn coder again", timeout=300).returncode == 0
        home = f"{p.name}_again-home"
        assert in_agent(engine, p, "again", "echo kept > ~/note").returncode == 0
        p.ok("stop", "again")

        unregister(engine, home)
        assert not registered(engine, home)
        assert f"register disk {home}" in p.up().stdout
        assert registered(engine, home)

        unregister(engine, home)
        p.ok("start", "again", timeout=300)
        assert registered(engine, home)
        assert on_disk(engine, p, "again", "/home/agent")
        assert in_agent(engine, p, "again", "cat ~/note").stdout.strip() == "kept"
