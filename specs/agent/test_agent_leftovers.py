# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""`egzo agent leftovers`: what instances that are gone left in the project, by name (#644).

    home       the volume <project>_<name>-home, after a removal that did not finish
    disk       the image of a home under Kata, <project>_<name>-home.img in the volume <project>_disks
    worktree   the volume <project>_ws.<workspace>.wt.<name>, which `agent rm` keeps
    branch     egzo/<name> in the base clone of a git workspace, which `agent rm --worktrees` keeps too

What an instance has is not a leftover, and neither is what the project shares: base clones and directory workspaces."""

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


def leftovers(project):
    """The leftovers by instance name, each a dict of its items by kind."""
    found = json.loads(project.ok("agent leftovers --json").stdout)
    return {left["name"]: {**left, "items": {item["kind"]: item for item in left["items"]}} for left in found}


@pytest.mark.usefixtures("github")
def test_what_agent_rm_keeps_is_listed_and_what_an_instance_has_is_not(sandbox, engine):
    p = sandbox
    p.spawn("coder", "alive")
    p.spawn("coder", "gone")
    commit = 'cd /home/agent/workspace/repo/gone && git -c user.email=a@b.c -c user.name=a commit --allow-empty -qm work'
    done = engine.exec(p.container("gone"), "sh", "-c", commit)
    assert done.returncode == 0, done.stderr
    assert not {"alive", "gone"} & set(leftovers(p)), "both have an instance"

    p.ok("agent rm --force gone")
    found = leftovers(p)
    assert "alive" not in found
    gone = found["gone"]
    assert gone["template"] == "coder" and gone["actor"] == "operator"
    assert set(gone["items"]) == {"worktree", "branch"}, "the home went with the instance"
    assert gone["items"]["worktree"] == {"kind": "worktree", "workspace": "repo", "name": p.worktree_volume("repo", "gone")}
    branch = gone["items"]["branch"]
    assert branch["workspace"] == "repo" and branch["name"] == "egzo/gone" and branch["unpushed"] == 1 and branch["committed"]
    shown = p.ok("agent leftovers").stdout
    assert shown.split()[:4] == ["NAME", "TEMPLATE", "ACTOR", "KIND"] and "egzo/gone" in shown and "alive" not in shown

    p.ok("agent spawn coder gone --reuse", timeout=300)
    assert "gone" not in leftovers(p), "taken up again"
    p.ok("agent rm --force --worktrees gone")
    gone = leftovers(p)["gone"]
    assert set(gone["items"]) == {"branch"} and "actor" not in gone, "a branch alone does not say who started the instance"


def test_the_home_of_a_removal_that_did_not_finish_is_listed(sandbox, engine):
    p = sandbox
    p.spawn("plain", "halfway")
    assert engine.run("rm", "-f", p.container("halfway")).returncode == 0
    assert "halfway" not in leftovers(p), "its network is there: it is an instance `agent rm` removes"
    for sidecar in ("control", "proxy"):
        engine.run("network", "disconnect", "-f", f"{p.name}_halfway", f"{p.name}-{sidecar}-1")
    removed = engine.run("network", "rm", f"{p.name}_halfway")
    assert removed.returncode == 0, removed.stderr
    halfway = leftovers(p)["halfway"]
    assert halfway["items"]["home"] == {"kind": "home", "name": p.home_volume("halfway")} and halfway["template"] == "plain"


def test_a_disk_image_whose_home_is_gone_is_listed_with_the_space_it_takes(sandbox, engine):
    p = sandbox
    disks, image = f"{p.name}_disks", f"{p.home_volume('imaged')}.img"
    labels = [f"{LABEL_PREFIX}{key}={value}" for key, value in {"project": p.name, "service": "disks", "kind": "disks"}.items()]
    created = engine.run("volume", "create", *[word for label in labels for word in ("--label", label)], disks)
    assert created.returncode == 0, created.stderr
    try:
        # as egzo makes one: sparse, and readable by root alone
        made = engine.in_volumes({disks: "/d"}, f"truncate -s 1G /d/{image} && chmod 600 /d/{image}")
        assert made.returncode == 0, made.stderr
        disk = leftovers(p)["imaged"]["items"]["disk"]
        assert disk["name"] == image and disk["bytes"] < 1 << 20, "what it takes on the host, not its size"
    finally:
        engine.run("volume", "rm", "-f", disks)
