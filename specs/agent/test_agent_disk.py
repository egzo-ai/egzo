# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Disk images for an instance (`runtime: {name: kata, disk: 8GB}`). Under Kata every volume reaches the guest over virtio-fs, slow on
small files; with disk:, an instance's home is one ext4 image of that size, which Kata attaches to the VM as a disk of its own. The
instance's workspaces are directories of its home, so a clone and the harness state share the disk; shared volumes (directory
workspaces, the base, the CA) stay as they are.

    <project>_disks                                             the images, <instance>-home.img each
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
    """Every spec writes its file and starts from no instance; it leaves none, so its image and its registration on the host go with it.
    A spec that does not apply to the platform skips before it writes one: there is nothing to retire."""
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
        if in_agent(engine, project, name, "cd /home/agent/workspace/repo && git rev-parse --verify -q HEAD >/dev/null").returncode == 0:
            return
        time.sleep(1)
    pytest.fail(f"{name} has no clone after 3 minutes:\n{engine.run('logs', engine.instance(project.name, name).name).stderr[-3000:]}")


def test_disk_under_a_runtime_that_is_not_kata_has_no_effect_and_leaves_no_image(project, engine):
    if engine.cli == "podman":
        pytest.skip("egzo refuses a template's runtime on Podman (#353)")
    p = project
    p.write(document(engine.agent_image(), {"name": engine.named_runtime(), "disk": "1GB"}))
    p.up()
    home = p.home_volume("plain")
    spawned = p.sh("agent spawn coder plain", timeout=300)
    assert spawned.returncode == 0, spawned.stderr
    assert NO_EFFECT in spawned.stderr, "egzo says the disk did nothing:\n" + spawned.stderr
    assert in_agent(engine, p, "plain", f"touch ~/works && {OWNED.format('~')}").returncode == 0, "the agent has its home, a folder of its own"
    assert not on_disk(engine, p, "plain", "/home/agent")
    assert f"{home}.img" not in images(engine, p), "the image made for nothing is deleted"
    assert not registered(engine, home), "and so is its registration"


def test_an_instance_has_one_disk_that_holds_its_home_and_its_clone(project, engine, kata, session_image, github):
    p = project
    p.write(kata_document(session_image, {"name": kata, "disk": "2GB"}))
    p.up()
    spawned = p.sh("agent spawn coder disky", timeout=300)
    assert spawned.returncode == 0, spawned.stderr
    assert NO_EFFECT not in spawned.stderr, spawned.stderr
    cloned(engine, p, "disky")
    home = p.home_volume("disky")
    workspace = "/home/agent/workspace"

    assert on_disk(engine, p, "disky", "/home/agent"), mount(engine, p, "disky", "/home/agent")
    assert mount(engine, p, "disky", f"{workspace}/repo") is None, "the clone is a directory of the disk, not a mount of its own"
    for shared in (f"{workspace}/data", "/etc/egzo/ca"):
        assert mount(engine, p, "disky", shared) is not None and not on_disk(engine, p, "disky", shared), f"{shared} is shared, not a disk"
    assert in_agent(engine, p, "disky", f"{OWNED.format('~')} && {OWNED.format(f'{workspace}/repo')}").returncode == 0, \
        "the home and the clone in it are the agent's own"
    assert images(engine, p) == [f"{home}.img"], "one image for the instance, whatever it holds"
    assert registered(engine, home)
    assert not engine.volume_exists(f"{p.name}_ws.repo.clone.disky"), "and no clone volume"
    assert in_agent(engine, p, "disky", f"echo kept > ~/note && echo kept > {workspace}/repo/note").returncode == 0

    p.ok("stop", "disky")
    p.ok("start", "disky", timeout=300)
    assert in_agent(engine, p, "disky", f"cat ~/note {workspace}/repo/note").stdout.split() == ["kept", "kept"], "a new VM finds the files"
    assert on_disk(engine, p, "disky", "/home/agent")

    p.ok("agent rm --force", "disky")
    assert images(engine, p) == [], "the disk goes with the instance, and the clone in it"
    assert not registered(engine, home)


def test_a_directory_of_the_host_is_shared_over_the_disk_both_ways(project, engine, kata):
    p = project
    notes = p.root / "notes"
    p.write({**document(engine.agent_image(), {"name": kata, "disk": "1GB"}, workspaces=["notes"]), "workspaces": {"notes": {"volume": "./notes"}}})
    p.up()
    (notes / "before.txt").write_text("from the host\n")
    p.ok("agent spawn coder sharing", timeout=300)
    there = "/home/agent/workspace/notes"
    assert on_disk(engine, p, "sharing", "/home/agent")
    assert mount(engine, p, "sharing", there) is not None and not on_disk(engine, p, "sharing", there), "the directory is shared, not on the disk"
    assert in_agent(engine, p, "sharing", f"cat {there}/before.txt").stdout == "from the host\n"
    wrote = in_agent(engine, p, "sharing", f"echo from the agent > {there}/agent.txt")
    assert wrote.returncode == 0, wrote.stderr
    assert (notes / "agent.txt").read_text() == "from the agent\n"
    (notes / "after.txt").write_text("while it runs\n")
    deadline = time.time() + 10
    while (seen := in_agent(engine, p, "sharing", f"cat {there}/after.txt").stdout) != "while it runs\n" and time.time() < deadline:
        time.sleep(0.5)
    assert seen == "while it runs\n"
    p.ok("agent rm --force", "sharing")
    assert sorted(f.name for f in notes.iterdir()) == ["after.txt", "agent.txt", "before.txt"], "only the disk goes with the instance"


def test_a_disk_that_a_container_mounts_is_not_removed_with_its_instance(project, engine, kata, session_image, github):
    p = project
    p.write(kata_document(session_image, {"name": kata, "disk": "2GB"}))
    p.up()
    assert p.sh("agent spawn coder twice", timeout=300).returncode == 0
    cloned(engine, p, "twice")
    assert in_agent(engine, p, "twice", "echo kept > /home/agent/workspace/repo/note").returncode == 0
    home = p.home_volume("twice")
    p.ok("stop", "twice")
    other = f"{p.name}-intruder"  # a container of the default runtime: it sees the empty folder of the volume
    started = engine.run("run", "-d", "--name", other, "-v", f"{home}:/x", engine.agent_image())
    assert started.returncode == 0, started.stderr
    try:
        assert p.sh("agent rm --force", "twice").returncode != 0, "the disk is mounted, and is not removed"
        assert engine.volume_exists(home) and f"{home}.img" in images(engine, p) and registered(engine, home), \
            "the instance's files stay in its image"
        refused = p.sh("agent spawn coder twice --reuse", timeout=300)
        assert refused.returncode != 0 and other in refused.stderr and home in refused.stderr, refused.stderr
        assert engine.instance(p.name, "twice") is None
    finally:
        engine.run("rm", "-f", other)
    assert p.sh("agent spawn coder twice --reuse", timeout=300).returncode == 0, "once it is the only one, the agent gets its disk"
    assert on_disk(engine, p, "twice", "/home/agent")
    assert in_agent(engine, p, "twice", "cat /home/agent/workspace/repo/note").stdout.strip() == "kept"


def test_a_disk_whose_home_volume_is_gone_is_never_replaced_and_reuse_takes_it_up(project, engine, kata):
    p = project
    p.write(document(engine.agent_image(), {"name": kata, "disk": "1GB"}))
    p.up()
    assert p.sh("agent spawn coder orphan", timeout=300).returncode == 0
    assert in_agent(engine, p, "orphan", "echo kept > ~/note && sync").returncode == 0
    home = p.home_volume("orphan")
    p.ok("agent rm --force --keep-data", "orphan")
    assert engine.run("volume", "rm", home).returncode == 0
    refused = p.sh("agent spawn coder orphan", timeout=300)
    assert refused.returncode != 0 and f"{home}.img" in refused.stderr and "--reuse" in refused.stderr, refused.stderr
    assert f"{home}.img" in images(engine, p)
    p.ok("agent spawn coder orphan --reuse", timeout=300)
    assert on_disk(engine, p, "orphan", "/home/agent")
    assert in_agent(engine, p, "orphan", "cat ~/note").stdout.strip() == "kept"


def test_a_recreated_instance_is_on_the_disk_it_had(project, engine, kata):
    p = project
    p.write(document(engine.agent_image(), {"name": kata, "disk": "1GB"}))
    p.up()
    assert p.sh("agent spawn coder remade", timeout=300).returncode == 0
    assert in_agent(engine, p, "remade", "echo kept > ~/note && sync").returncode == 0
    said = p.ok("agent recreate remade --force", timeout=300)
    assert NO_EFFECT not in said.stdout + said.stderr
    assert on_disk(engine, p, "remade", "/home/agent")
    assert in_agent(engine, p, "remade", "cat ~/note").stdout.strip() == "kept"
    assert images(engine, p) == [f"{p.home_volume('remade')}.img"]


def test_up_does_not_take_an_instance_off_its_disk_without_force(project, engine, kata):
    p = project
    p.write(document(engine.agent_image(), {"name": kata, "disk": "1GB"}))
    p.up()
    assert p.sh("agent spawn coder moved", timeout=300).returncode == 0
    assert in_agent(engine, p, "moved", "echo kept > ~/note && sync").returncode == 0
    p.ok("stop moved")
    before = engine.instance(p.name, "moved").raw["Id"]
    p.write(document(engine.agent_image(), {"name": engine.default_runtime()}))
    refused = p.sh("project up", timeout=300)
    assert refused.returncode != 0 and "moved: its home is a disk image" in refused.stderr and "--force" in refused.stderr
    assert engine.instance(p.name, "moved").raw["Id"] == before
    p.write(document(engine.agent_image(), {"name": kata, "disk": "1GB"}, env={"V": "2"}))
    p.up()
    p.ok("start moved", timeout=300)
    assert in_agent(engine, p, "moved", "cat ~/note").stdout.strip() == "kept"


def test_down_keeps_a_disk_that_reuse_takes_up_again_and_volumes_deletes_it(project, engine, kata):
    p = project
    p.write(document(engine.agent_image(), {"name": kata, "disk": "1GB"}))
    p.up()
    assert p.sh("agent spawn coder downed", timeout=300).returncode == 0
    assert in_agent(engine, p, "downed", "echo kept > ~/note && sync").returncode == 0
    home = p.home_volume("downed")
    p.ok("project down --force", timeout=300)
    assert engine.volume_exists(home) and f"{home}.img" in images(engine, p)
    p.write(document(engine.agent_image(), {"name": kata, "disk": "1GB"}, env={"V": "2"}))
    p.up()
    p.ok("agent spawn coder downed --reuse", timeout=300)
    assert in_agent(engine, p, "downed", "echo $V").stdout == "2\n", "the template is the new one"
    assert on_disk(engine, p, "downed", "/home/agent")
    assert in_agent(engine, p, "downed", "cat ~/note").stdout.strip() == "kept"
    p.ok("project down --force --volumes", timeout=300)
    assert engine.resources(p.name) == [] and not registered(engine, home)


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


def test_under_kata_tmp_is_a_tmpfs_of_the_guest_beside_the_disk(project, engine, kata):
    """With disk:, the home is the VM's own disk, and /tmp and /var/tmp a tmpfs of the guest (half the agent's memory, as on every
    runtime): neither a build's home nor its temporary files go over virtio-fs."""
    p = project
    p.write(document(engine.agent_image(), {"name": kata, "disk": "1GB"}, resources={"memory": "2g"}))
    p.up()
    with host_state_on_failure(engine, p):
        spawned = p.sh("agent spawn coder scratch", timeout=300)
        assert spawned.returncode == 0, spawned.stderr
        assert on_disk(engine, p, "scratch", "/home/agent")
        for target in ("/tmp", "/var/tmp"):
            assert mount(engine, p, "scratch", target) == ("/", "tmpfs"), target
            size = in_agent(engine, p, "scratch", f"df -k {target} | awk 'NR==2 {{print $2}}'").stdout.strip()
            assert size == str(1024 * 1024), f"{target} is {size} kB"
