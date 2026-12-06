# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Git workspaces in clone mode (`git: {url: ..., layout: clone}`): each instance has a full clone of its own, and nothing of one agent is
mounted in another. egzo never takes an agent's work back: agents share it themselves, usually with a push to the remote.

    <project>_ws.repo.base            the base clone, made by `up` and fetched into by `spawn`, read-only at /workspace/repo/.base
    <project>_ws.repo.clone.coder-1   the clone of the instance coder-1, at /workspace/repo

The agent clones the base into its volume itself when it starts (`egzo agent run`, the entrypoint of every harness image), on a new
branch egzo/<instance>, with `origin` set to the remote's URL. The agents here run the session image (`egzo agent run`, with git), so their
clone is made as in a harness image. One project is up for the module; every spec starts with no instance and no clone volume."""

import json
import time

import pytest

from conftest import LABEL_PREFIX
from support import custom, spec

REPO = "https://github.com/octocat/Hello-World.git"
COMMIT = "git -c user.email=a@b.c -c user.name=a commit -q --allow-empty -m"

pytestmark = pytest.mark.usefixtures("github")


def document(session_image):
    agent = {"env": {"FAKE_TUI": "cat"}}
    return spec(
        egress={"default": {"allow": ["github.com"]}},
        workspaces={"repo": {"git": {"url": REPO, "layout": "clone"}}, "tree": {"git": {"url": REPO}}},
        agents={
            "coder": custom(session_image, workspaces=["repo"], **agent),
            "both": custom(session_image, workspaces=["repo", "tree"], **agent),
        },
    )


@pytest.fixture(scope="module")
def sandbox(shared_project, engine, egzo):
    shared_project.up(document(engine.session_image(egzo.binary)))
    return shared_project


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox, engine, egzo):
    sandbox.retire()
    sandbox.write(document(engine.session_image(egzo.binary)))
    yield


def clone_volume(project, instance, workspace="repo"):
    return f"{project.name}_ws.{workspace}.clone.{instance}"


def in_agent(engine, project, name, command):
    return engine.exec(engine.instance(project.name, name).name, "sh", "-c", command)


def in_clone(engine, project, name, command):
    """A shell command in the agent's own clone, as the agent."""
    result = in_agent(engine, project, name, f"cd /workspace/repo && {command}")
    assert result.returncode == 0, result.stderr
    return result.stdout.strip()


def cloned(project, engine, name):
    """Wait until the agent has made its clone, which it does when it starts."""
    deadline = time.time() + 120
    while time.time() < deadline:
        if in_agent(engine, project, name, "cd /workspace/repo && git rev-parse --verify -q HEAD >/dev/null").returncode == 0:
            return name
        time.sleep(1)
    pytest.fail(f"{name} has no clone after 2 minutes:\n{engine.run('logs', engine.instance(project.name, name).name).stderr[-3000:]}")


def spawned(project, engine, template, name, *args):
    assert project.spawn(template, name, *args) == name
    return cloned(project, engine, name)


def base_git(engine, project, *args):
    quoted = " ".join("'" + a.replace("'", "'\\''") + "'" for a in args)
    result = engine.in_volumes({project.base_volume("repo"): "/b"}, f"git config --global --add safe.directory '*' && git {quoted}", workdir="/b")
    assert result.returncode == 0, result.stderr
    return result.stdout.strip()


def activities(project, name):
    rows = [json.loads(line) for line in project.ok("events").stdout.splitlines() if line.startswith("{")]
    return [e["text"] for e in rows if e["type"] == "activity" and e.get("agent") == name]


def test_a_layout_left_out_is_worktree_and_spawn_mounts_a_clone_of_its_own_and_the_base_read_only(sandbox, engine):
    p = sandbox
    first, second = spawned(p, engine, "coder", "c1"), spawned(p, engine, "coder", "c2")

    container = engine.instance(p.name, first)
    mounts = {m["Destination"]: m for m in container.raw["Mounts"] if m["Type"] == "volume"}
    assert mounts["/workspace/repo"]["Name"] == clone_volume(p, first) and mounts["/workspace/repo"]["RW"], "its own clone, at the workspace's path"
    assert mounts["/workspace/repo/.base"]["Name"] == p.base_volume("repo") and not mounts["/workspace/repo/.base"]["RW"], "the base, read only"
    assert not any(second in m["Name"].removeprefix(p.name) for m in mounts.values()), "never another instance's clone"
    assert container.raw["Config"]["WorkingDir"] == "/workspace/repo"
    [volume] = [r for r in engine.resources(p.name) if r.name == clone_volume(p, first)]
    labels = {k.removeprefix(LABEL_PREFIX): v for k, v in volume.labels.items()}
    assert (labels["kind"], labels["workspace"], labels["instance"]) == ("workspace", "repo", first)
    assert "preparing" in activities(p, first), "the agent shows as preparing while it clones"

    assert in_clone(engine, p, first, "git branch --show-current") == f"egzo/{first}"
    assert in_clone(engine, p, first, "git rev-parse --is-shallow-repository") == "false", "a full clone"
    assert in_clone(engine, p, first, "git rev-parse HEAD") == base_git(engine, p, "rev-parse", "refs/egzo/fetched"), "from what spawn fetched"
    assert in_clone(engine, p, first, "ls") != "", "with its files checked out"
    assert in_clone(engine, p, first, "git status --porcelain") == "", "the base under it is not something to commit"
    assert in_clone(engine, p, first, "git remote get-url origin") == REPO, "origin is the remote"
    in_clone(engine, p, first, "git fetch -q origin")  # through the proxy, as the agent

    for write in ("touch /workspace/repo/.base/x", "cd /workspace/repo/.base && git update-ref refs/heads/mine HEAD"):
        assert in_agent(engine, p, first, write).returncode != 0, f"the agent wrote to the base: {write}"

    in_clone(engine, p, first, f"{COMMIT} mine && git tag mine && git branch extra && git config egzo.spec planted && echo x > wip")
    assert "mine" not in in_clone(engine, p, second, "git log --format=%s --all")
    assert in_clone(engine, p, second, "git tag") == ""
    assert "extra" not in in_clone(engine, p, second, "git branch --all")
    assert in_agent(engine, p, second, "cd /workspace/repo && git config egzo.spec").returncode != 0
    assert in_agent(engine, p, second, "test -e /workspace/repo/wip").returncode != 0
    assert "mine" not in base_git(engine, p, "log", "--format=%s", "--all"), "nor the base: egzo takes nothing back"

    both = spawned(p, engine, "both", "c3")  # one agent, one workspace of each layout
    volumes = {m["Destination"]: m["Name"] for m in engine.instance(p.name, both).raw["Mounts"] if m["Type"] == "volume"}
    assert volumes["/workspace/repo"] == clone_volume(p, both)
    assert volumes["/workspace/tree/c3"] == p.worktree_volume("tree", both) and volumes["/workspace/tree/.base"] == p.base_volume("tree")


def test_an_instance_is_told_its_own_clone_and_to_share_work_by_pushing_and_nothing_of_a_shared_base(sandbox, engine):
    p = sandbox
    name = spawned(p, engine, "coder", "told")
    env = dict(e.split("=", 1) for e in engine.instance(p.name, name).raw["Config"]["Env"])
    assert json.loads(env["EGZO_WORKSPACE_INFO"]) == [
        {"name": "repo", "kind": "git", "path": "/workspace/repo", "mode": "rw", "branch": "egzo/told", "layout": "clone", "origin": REPO},
    ]
    told = in_agent(engine, p, name, "cat /tmp/egzo/instructions.md")
    assert told.returncode == 0, told.stderr
    text = told.stdout
    for needed in ("/workspace/repo: your own full git clone", "egzo/told", "push", "origin"):
        assert needed in text, f"{needed!r} is not in what the agent is told:\n{text}"
    for unwanted in ("worktree", "prune", "share its base", "git show", ".base"):
        assert unwanted not in text, f"an agent in clone mode is told about {unwanted!r}:\n{text}"


def test_a_removed_instances_clone_survives_and_reuse_continues_in_it(sandbox, engine):
    p = sandbox
    name = spawned(p, engine, "coder", "keep")
    in_clone(engine, p, name, f"{COMMIT} 'not pushed' && echo 'not committed' > wip")
    p.ok(f"agent rm --force {name}")
    assert engine.instance(p.name, name) is None and engine.volume_exists(clone_volume(p, name)), "rm keeps the clone"
    refused = p.sh(f"agent spawn coder {name}", timeout=400)
    assert refused.returncode != 0 and clone_volume(p, name) in refused.stderr and "--reuse" in refused.stderr
    spawned(p, engine, "coder", name, "--reuse")
    assert in_clone(engine, p, name, "cat wip") == "not committed", "reuse continues in the clone, left as it was"
    assert in_clone(engine, p, name, "git log -1 --format=%s") == "not pushed"

    p.ok(f"agent stop {name}")
    p.ok(f"agent start {name}")
    cloned(p, engine, name)
    assert in_clone(engine, p, name, "git log -1 --format=%s") == "not pushed", "a restart leaves the clone as it is"

    p.ok(f"agent rm --force --worktrees {name}")
    assert not engine.volume_exists(clone_volume(p, name)), "--worktrees deletes the clone"
    assert "egzo/keep" not in base_git(engine, p, "branch", "--list"), "the branch was only ever in the clone"
    spawned(p, engine, "coder", name)  # the name is free again: nothing in the base holds it
    assert in_clone(engine, p, name, "git log -1 --format=%s") != "not pushed"


def test_a_name_is_kept_taken_by_its_kept_clone_volume(sandbox, engine):
    p = sandbox
    first = p.spawn("coder")
    p.ok(f"agent rm --force {first}")
    number = int(first.rsplit("-", 1)[1])
    assert p.spawn("coder") == f"coder-{number + 1}", "an automatic name skips the one a clone volume was left under"


def test_a_half_made_clone_is_made_again(sandbox, engine):
    p = sandbox
    name = spawned(p, engine, "coder", "half")
    p.ok(f"agent stop {name}")
    broken = engine.in_volumes({clone_volume(p, name): "/w"}, "rm -rf /w/.git/* && mkdir /w/.git/objects && echo left > /w/stray")
    assert broken.returncode == 0, broken.stderr
    p.ok(f"agent start {name}")
    cloned(p, engine, name)
    assert in_clone(engine, p, name, "git branch --show-current") == f"egzo/{name}"
    assert in_clone(engine, p, name, "git status --porcelain") == "", "what was left of it is gone"


def github_audit(project, agent):
    events = [json.loads(line) for line in project.ok("proxy log").stdout.splitlines() if line.startswith("{")]
    return [e for e in events if e.get("host") == "github.com" and e.get("agent") == agent]


def test_spawn_fetches_into_the_base_as_the_instance_unless_told_not_to(sandbox, engine):
    p = sandbox
    fetched = spawned(p, engine, "coder", "fetcher")
    assert github_audit(p, fetched), "the fetch into the base goes through the proxy as the instance"
    quiet = p.spawn("coder", "quiet", "--no-fetch")
    assert not github_audit(p, quiet), "--no-fetch does not touch the network"
    cloned(p, engine, quiet)
    assert in_clone(engine, p, quiet, "git branch --show-current") == "egzo/quiet"
