# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""What an instance has besides its container, and what is left of it once the container is gone (#644).

    home       the volume <project>_<name>-home
    disk       the image of a home under Kata, <project>_<name>-home.img in the volume <project>_disks
    worktree   the volume <project>_ws.<workspace>.wt.<name>
    branch     egzo/<name> in the base clone of a git workspace

`agent rm` deletes all of it. It stays with `--keep-data`, or when a removal fails partway: `agent ls --removed` lists it by name,
`agent spawn --reuse` takes it up again, `agent rm NAME` deletes it, and `agent prune` deletes that of every such name. What the project
shares is never in it: base clones and directory workspaces."""

import contextlib
import json

import pytest

from conftest import LABEL_PREFIX
from support import custom, spec

REPO = "https://github.com/octocat/Hello-World.git"


@pytest.fixture(scope="module")
def sandbox(shared_project, engine):
    shared_project.up(spec(
        egress={"default": {"allow": ["github.com"]}},
        workspaces={"repo": {"git": {"url": REPO}}, "notes": {}},
        agents={"coder": custom(engine.agent_image(), workspaces=["repo", "notes"]), "plain": custom(engine.agent_image(), workspaces=["notes"])},
    ))
    return shared_project


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox):
    sandbox.retire()
    yield


def removed(project):
    """The removed agents by name, each a dict of its items by kind."""
    found = json.loads(project.ok("agent ls --removed --json").stdout)
    for left in found:
        kinds = [item["kind"] for item in left["items"]]
        assert len(kinds) == len(set(kinds)), f"these projects have one git workspace: one item of a kind for {left['name']}: {kinds}"
    assert len(found) == len({left["name"] for left in found}), found
    return {left["name"]: {**left, "items": {item["kind"]: item for item in left["items"]}} for left in found}


def work_in(engine, project, name):
    """Commit once in the instance's worktree, and leave a file that is not committed."""
    done = engine.exec(project.container(name), "sh", "-c", f"cd /home/agent/workspace/repo/{name} && echo wip > wip.txt && "
                       "git -c user.email=a@b.c -c user.name=a commit --allow-empty -qm work && echo mine > /home/agent/note")
    assert done.returncode == 0, done.stderr


def lose_container(engine, project, name):
    """Take away an instance's container and network by hand: what a removal that failed partway leaves."""
    assert engine.run("rm", "-f", project.container(name)).returncode == 0
    for sidecar in ("control", "proxy"):
        engine.run("network", "disconnect", "-f", f"{project.name}_{name}", f"{project.name}-{sidecar}-1")
    gone = engine.run("network", "rm", f"{project.name}_{name}")
    assert gone.returncode == 0, gone.stderr


@pytest.mark.usefixtures("github")
def test_rm_keep_data_leaves_what_the_instance_had_and_a_plain_rm_deletes_it_all(sandbox, engine):
    p = sandbox
    before = set(removed(p))
    p.spawn("coder", "alive")
    p.spawn("coder", "gone")
    work_in(engine, p, "gone")
    assert not {"alive", "gone"} & set(removed(p)), "both have an instance"

    p.ok("agent rm --force --keep-data gone")
    assert engine.instance(p.name, "gone") is None
    found = removed(p)
    assert set(found) - before == {"gone"}
    gone = found["gone"]
    assert gone["template"] == "coder" and gone["actor"] == "operator"
    assert set(gone["items"]) == {"home", "worktree", "branch"}
    assert gone["items"]["home"] == {"kind": "home", "name": p.home_volume("gone")}
    assert gone["items"]["worktree"] == {"kind": "worktree", "workspace": "repo", "name": p.worktree_volume("repo", "gone")}
    branch = gone["items"]["branch"]
    assert branch["workspace"] == "repo" and branch["name"] == "egzo/gone" and branch["unpushed"] == 1 and branch["committed"]
    shown = p.ok("agent ls --removed").stdout
    assert shown.split()[:4] == ["NAME", "TEMPLATE", "ACTOR", "KIND"] and "egzo/gone" in shown and "alive" not in shown
    again = p.sh("agent rm --keep-data gone")
    assert again.returncode != 0 and "gone" in again.stderr and "gone" in removed(p), "there is nothing left to remove but the data"

    for template in ("coder", "plain"):
        refused = p.sh(f"agent spawn {template} gone", timeout=300)
        assert refused.returncode != 0 and "--reuse" in refused.stderr and "agent rm gone" in refused.stderr
        for item in (p.home_volume("gone"), p.worktree_volume("repo", "gone"), "egzo/gone"):
            assert item in refused.stderr, "every item is named, whether the template would use it or not"
    assert engine.instance(p.name, "gone") is None and removed(p)["gone"] == gone, "nothing was made, and nothing touched"
    p.ok("agent spawn coder gone --reuse", timeout=300)
    assert "gone" not in removed(p), "taken up again"
    seen = engine.exec(p.container("gone"), "sh", "-c", "cat /home/agent/note /home/agent/workspace/repo/gone/wip.txt")
    assert seen.stdout == "mine\nwip\n", "with its home and its worktree"

    deleted = p.ok("agent rm --force gone").stderr
    assert "egzo/gone" in deleted and "1 commit" in deleted, "the work that was not pushed is named"
    assert "gone" not in removed(p)
    assert not engine.volume_exists(p.home_volume("gone")) and not engine.volume_exists(p.worktree_volume("repo", "gone"))
    assert engine.volume_exists(p.base_volume("repo")) and engine.volume_exists(p.volume("notes")), "what is shared stays"
    p.ok("agent spawn coder gone", timeout=300)
    assert engine.exec(p.container("gone"), "sh", "-c", "test ! -e /home/agent/note && test ! -e /home/agent/workspace/repo/gone/wip.txt").returncode == 0


@pytest.mark.usefixtures("github")
def test_a_branch_git_cannot_read_is_listed_hides_no_other_and_is_deleted(sandbox, engine):
    """Agents write the base clone: a branch there can name a commit that is missing, and a crash can leave its file empty."""
    p = sandbox
    p.spawn("coder", "whole")
    p.ok("agent rm --force --keep-data whole")
    refs = {p.base_volume("repo"): "/base"}
    heads = "/base/.git/refs/heads/egzo"
    try:
        made = engine.in_volumes(refs, f"echo {'ab' * 20} > {heads}/broken && : > {heads}/empty")
        assert made.returncode == 0, made.stderr
        found = removed(p)
        for name in ("broken", "empty"):
            assert found[name]["items"] == {"branch": {"kind": "branch", "workspace": "repo", "name": f"egzo/{name}"}}
        assert found["whole"]["items"]["branch"]["unpushed"] == 0
        p.ok("agent rm broken empty whole")
        assert set(found) - set(removed(p)) == {"broken", "empty", "whole"}
        p.ok("agent spawn coder empty", timeout=300)
    finally:
        engine.in_volumes(refs, f"rm -f {heads}/broken {heads}/empty")


def test_rm_finishes_a_removal_that_failed_partway(sandbox, engine):
    p = sandbox
    p.spawn("plain", "halfway")
    intruder = f"{p.name}-intruder"
    assert engine.run("run", "-d", "--name", intruder, "-v", f"{p.home_volume('halfway')}:/x", engine.agent_image()).returncode == 0
    try:
        failed = p.sh("agent rm --force halfway")
        assert failed.returncode != 0 and p.home_volume("halfway") in failed.stderr and "agent rm halfway" in failed.stderr
        assert engine.instance(p.name, "halfway") is None and set(removed(p)["halfway"]["items"]) == {"home"}
    finally:
        engine.run("rm", "-f", intruder)
    p.ok("agent rm halfway")
    assert "halfway" not in removed(p) and not engine.volume_exists(p.home_volume("halfway"))
    unknown = p.sh("agent rm halfway")
    assert unknown.returncode != 0 and "halfway" in unknown.stderr


def test_what_is_left_without_a_network_is_listed_and_before_that_it_is_an_instance(sandbox, engine):
    p = sandbox
    p.spawn("plain", "lost")
    assert engine.run("rm", "-f", p.container("lost")).returncode == 0
    assert "lost" not in removed(p), "its network is there: it is an instance"
    p.ok("agent rm lost")
    p.spawn("plain", "lost")
    lose_container(engine, p, "lost")
    lost = removed(p)["lost"]
    assert set(lost["items"]) == {"home"} and lost["template"] == "plain"
    p.ok("agent rm lost")
    assert "lost" not in removed(p)


@contextlib.contextmanager
def orphan_image(engine, p):
    """The disk image of the home of `imaged`, which has no home, made as egzo makes one: sparse, and readable by root alone."""
    disks, image = f"{p.name}_disks", f"{p.home_volume('imaged')}.img"
    labels = [f"{LABEL_PREFIX}{key}={value}" for key, value in {"project": p.name, "service": "disks", "kind": "disks"}.items()]
    created = engine.run("volume", "create", *[word for label in labels for word in ("--label", label)], disks)
    assert created.returncode == 0, created.stderr
    try:
        made = engine.in_volumes({disks: "/d"}, f"truncate -s 1G /d/{image} && chmod 600 /d/{image} && touch /d/other.img")
        assert made.returncode == 0, made.stderr
        yield image
    finally:
        engine.run("volume", "rm", "-f", disks)


@pytest.fixture
def disk_image(sandbox, engine):
    with orphan_image(engine, sandbox) as image:
        yield image


def test_a_disk_image_whose_home_is_gone_is_listed_refuses_a_spawn_and_is_deleted(sandbox, engine, disk_image, request):
    if engine.rootless:
        # the helper that deletes an image needs Kata's folder in /run, which a rootless engine cannot make: it makes no image either
        request.applymarker(pytest.mark.xfail(strict=True, reason="a rootless engine has no disk images"))
    p = sandbox
    assert {kind: item["name"] for kind, item in removed(p)["imaged"]["items"].items()} == {"disk": disk_image}
    refused = p.sh("agent spawn plain imaged", timeout=300)
    assert refused.returncode != 0 and disk_image in refused.stderr and "--reuse" in refused.stderr
    # Kata would mount it, and it holds no filesystem: agent/test_agent_disk.py takes up a real one. Podman has no Kata, nor disk images.
    if engine.cli == "docker" and not engine.kata:
        p.ok("agent spawn plain imaged --reuse", timeout=300)
        p.ok("agent rm --force --keep-data imaged")
        assert set(removed(p)["imaged"]["items"]) == {"home", "disk"}, "a spawn never deletes an image it did not make"
    p.ok("agent rm imaged")
    assert "imaged" not in removed(p)
    assert engine.in_volumes({f"{p.name}_disks": "/d"}, "ls /d").stdout.split() == ["other.img"], "only its own"


def test_a_disk_image_that_cannot_be_deleted_fails_the_removal(sandbox, engine, disk_image):
    p = sandbox
    disks = {f"{p.name}_disks": "/d"}
    assert engine.in_volumes(disks, f"rm /d/{disk_image} && mkdir -p /d/{disk_image}/x").returncode == 0  # nothing deletes it as a file
    failed = p.sh("agent rm --json imaged")
    assert failed.returncode != 0 and "disk images" in failed.stderr and json.loads(failed.stdout) == {"removed": []}
    assert "imaged" in removed(p)


def test_a_disk_image_is_listed_with_the_space_it_takes_on_the_host_not_its_size(sandbox, engine, disk_image, request):
    if engine.gvisor:
        # stat(2) in a sandbox gives a sparse file the blocks of a full one, and the helper that looks runs in one
        request.applymarker(pytest.mark.xfail(strict=True, reason="under gVisor a sparse file seems to take its whole size"))
    assert removed(sandbox)["imaged"]["items"]["disk"]["bytes"] < 1 << 20


def test_down_keeps_the_disk_images_and_volumes_deletes_them(live_project, engine):
    if engine.cli == "podman":
        pytest.skip("disk images are Kata's, which needs Docker")
    p = live_project
    p.up(spec(agents={"plain": custom(engine.agent_image())}))
    with orphan_image(engine, p) as image:
        down = p.ok("project down").stdout
        assert f"keep volume {p.name}_disks" in down
        assert removed(p)["imaged"]["items"]["disk"]["name"] == image
        p.ok("project down --volumes")
        assert engine.resources(p.name) == [], "with the disks volume, whatever it holds"


def test_an_automatic_name_skips_the_names_that_left_a_home(sandbox):
    p = sandbox
    p.spawn("plain", "plain-1")
    p.ok("agent rm --force --keep-data plain-1")
    assert p.spawn("plain") == "plain-2"
    p.ok("agent rm plain-1")
    assert p.spawn("plain") == "plain-1", "free again"


@pytest.mark.usefixtures("github")
def test_a_branch_another_instance_has_checked_out_stays_and_does_not_stop_a_prune(sandbox, engine):
    p = sandbox
    for name in ("blocked", "holder", "zed"):
        p.spawn("coder", name)
    p.ok("agent rm --force --keep-data blocked zed")
    checkout = lambda branch: engine.exec(p.container("holder"), "git", "-C", "/home/agent/workspace/repo/holder", "checkout", "-q",
                                          "--ignore-other-worktrees", branch)
    taken = checkout("egzo/blocked")
    assert taken.returncode == 0, taken.stderr

    pruned = p.sh("agent prune --force --json")
    assert pruned.returncode != 0 and "egzo/blocked" in pruned.stderr and "worktree" in pruned.stderr, "it says what is in the way"
    assert json.loads(pruned.stdout) == {"removed": ["zed"]}, "the others go"
    left = removed(p)
    assert set(left) == {"blocked"} and set(left["blocked"]["items"]) == {"branch"}

    assert checkout("egzo/holder").returncode == 0
    p.ok("agent rm blocked")
    assert removed(p) == {}


@pytest.mark.usefixtures("github")
def test_prune_deletes_the_data_of_removed_instances_and_touches_no_instance(sandbox, engine):
    p = sandbox
    for name, template in (("old-1", "plain"), ("old-2", "coder"), ("resting", "coder")):
        p.spawn(template, name)
    p.ok("agent rm --force --keep-data old-1 old-2")
    p.ok("stop resting")

    dry = p.ok("agent prune --dry-run").stdout
    assert p.home_volume("old-1") in dry and p.home_volume("old-2") in dry and "resting" not in dry
    assert p.worktree_volume("repo", "old-2") in dry and "egzo/old-2" in dry
    refused = p.sh("agent prune", input="n\n")
    assert refused.returncode != 0 and "[y/N]" in refused.stderr and p.home_volume("old-1") in refused.stderr, "it lists what goes, and asks"
    assert {"old-1", "old-2"} <= set(removed(p))

    assert json.loads(p.ok("agent prune --force --json").stdout) == {"removed": ["old-1", "old-2"]}
    assert removed(p) == {}
    assert not engine.volume_exists(p.worktree_volume("repo", "old-2"))
    assert engine.instance(p.name, "resting") is not None and engine.volume_exists(p.home_volume("resting"))
    assert engine.volume_exists(p.worktree_volume("repo", "resting"))
    assert "nothing to delete" in p.ok("agent prune").stderr
