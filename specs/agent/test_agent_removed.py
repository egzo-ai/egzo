# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""`egzo agent ls --removed`: the instances that are gone and left data in the project (#644).

    home       the volume <project>_<name>-home, after a removal that did not finish
    disk       the image of a home under Kata, <project>_<name>-home.img in the volume <project>_disks
    worktree   the volume <project>_ws.<workspace>.wt.<name>, which `agent rm` keeps
    branch     egzo/<name> in the base clone of a git workspace, which `agent rm --worktrees` keeps too

What an instance has is not listed, and neither is what the project shares: base clones and directory workspaces."""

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


@pytest.mark.usefixtures("github")
def test_what_agent_rm_keeps_is_listed_and_what_an_instance_has_is_not(sandbox, engine):
    p = sandbox
    before = set(removed(p))
    p.spawn("coder", "alive")
    p.spawn("coder", "gone")
    commit = 'cd /home/agent/workspace/repo/gone && git -c user.email=a@b.c -c user.name=a commit --allow-empty -qm work'
    done = engine.exec(p.container("gone"), "sh", "-c", commit)
    assert done.returncode == 0, done.stderr
    assert not {"alive", "gone"} & set(removed(p)), "both have an instance"

    p.ok("agent rm --force gone")
    found = removed(p)
    assert set(found) - before == {"gone"}
    gone = found["gone"]
    assert gone["template"] == "coder" and gone["actor"] == "operator"
    assert set(gone["items"]) == {"worktree", "branch"}, "the home went with the instance"
    assert gone["items"]["worktree"] == {"kind": "worktree", "workspace": "repo", "name": p.worktree_volume("repo", "gone")}
    branch = gone["items"]["branch"]
    assert branch["workspace"] == "repo" and branch["name"] == "egzo/gone" and branch["unpushed"] == 1 and branch["committed"]
    shown = p.ok("agent ls --removed").stdout
    assert shown.split()[:4] == ["NAME", "TEMPLATE", "ACTOR", "KIND"] and "egzo/gone" in shown and "alive" not in shown

    p.ok("agent spawn coder gone --reuse", timeout=300)
    assert "gone" not in removed(p), "taken up again"
    p.ok("agent rm --force --worktrees gone")
    gone = removed(p)["gone"]
    assert set(gone["items"]) == {"branch"} and "actor" not in gone, "a branch alone does not say who started the instance"


@pytest.mark.usefixtures("github")
def test_a_branch_git_cannot_read_is_listed_and_hides_no_other(sandbox, engine):
    """Agents write the base clone: a branch there can name a commit that is missing."""
    p = sandbox
    p.spawn("coder", "whole")
    p.ok("agent rm --force whole")
    refs = {p.base_volume("repo"): "/base"}
    broken = "/base/.git/refs/heads/egzo/broken"
    try:
        made = engine.in_volumes(refs, f"echo {'ab' * 20} > {broken}")
        assert made.returncode == 0, made.stderr
        found = removed(p)
        assert found["broken"]["items"]["branch"] == {"kind": "branch", "workspace": "repo", "name": "egzo/broken"}
        assert found["whole"]["items"]["branch"]["unpushed"] == 0
    finally:
        engine.in_volumes(refs, f"rm -f {broken}")


def test_the_home_of_a_removal_that_did_not_finish_is_listed(sandbox, engine):
    p = sandbox
    before = set(removed(p))
    p.spawn("plain", "halfway")
    assert engine.run("rm", "-f", p.container("halfway")).returncode == 0
    assert "halfway" not in removed(p), "its network is there: it is an instance `agent rm` removes"
    for sidecar in ("control", "proxy"):
        engine.run("network", "disconnect", "-f", f"{p.name}_halfway", f"{p.name}-{sidecar}-1")
    gone = engine.run("network", "rm", f"{p.name}_halfway")
    assert gone.returncode == 0, gone.stderr
    found = removed(p)
    assert set(found) - before == {"halfway"}
    halfway = found["halfway"]
    assert halfway["items"] == {"home": {"kind": "home", "name": p.home_volume("halfway")}} and halfway["template"] == "plain"


@pytest.fixture
def disk_image(sandbox, engine):
    """The disk image of the home of `imaged`, which has no home, made as egzo makes one: sparse, and readable by root alone."""
    p = sandbox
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


def test_a_disk_image_whose_home_is_gone_is_listed(sandbox, disk_image):
    assert {kind: item["name"] for kind, item in removed(sandbox)["imaged"]["items"].items()} == {"disk": disk_image}


def test_a_disk_image_is_listed_with_the_space_it_takes_on_the_host_not_its_size(sandbox, engine, disk_image, request):
    if engine.gvisor:
        # stat(2) in a sandbox gives a sparse file the blocks of a full one, and the helper that looks runs in one
        request.applymarker(pytest.mark.xfail(strict=True, reason="under gVisor a sparse file seems to take its whole size"))
    assert removed(sandbox)["imaged"]["items"]["disk"]["bytes"] < 1 << 20
