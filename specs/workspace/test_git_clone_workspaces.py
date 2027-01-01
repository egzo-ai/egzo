# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Git workspaces in clone mode (`git: {url: ..., layout: clone}`): each instance has a full clone of its own, inside its home, and
nothing of one agent is mounted in another. egzo never takes an agent's work back: agents share it themselves, usually with a push
to the remote.

    <project>_<instance>-home     the instance's home, and its clone at /home/agent/workspace/repo in it

There is no base clone and no clone volume. The agent clones the remote itself when it starts (`egzo agent run`, the entrypoint of
every harness image), on a new branch egzo/<instance>, with `origin` set to the remote's URL: `spawn` does no git work and no
network for a clone workspace, and `up` makes no base for one. The clone lives and dies with the instance's home. The agents here
run the session image (`egzo agent run`, with git), so their clone is made as in a harness image. One project is up for the
module; every spec starts with no instance and no kept home."""

import json
import time

import pytest

from conftest import LABEL_PREFIX
from support import custom, spec

REPO = "https://github.com/octocat/Hello-World.git"
WORKSPACE = "/home/agent/workspace"
CLONE = f"{WORKSPACE}/repo"
COMMIT = "git -c user.email=a@b.c -c user.name=a commit -q --allow-empty -m"

pytestmark = pytest.mark.usefixtures("github")


def document(session_image, **env):
    agent = {"env": {"FAKE_TUI": "cat", **env}}
    return spec(
        egress={"default": {"allow": ["github.com"]}},
        workspaces={"repo": {"git": {"url": REPO, "layout": "clone"}}, "tree": {"git": {"url": REPO}}},
        agents={
            "coder": custom(session_image, workspaces=["repo"], **agent),
            "both": custom(session_image, workspaces=["repo", "tree"], **agent),
            "tree": custom(session_image, workspaces=["tree"], **agent),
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


def in_agent(engine, project, name, command):
    return engine.exec(engine.instance(project.name, name).name, "sh", "-c", command)


def in_clone(engine, project, name, command):
    """A shell command in the agent's own clone, as the agent."""
    result = in_agent(engine, project, name, f"cd {CLONE} && {command}")
    assert result.returncode == 0, result.stderr
    return result.stdout.strip()


def cloned(project, engine, name):
    """Wait until the agent has made its clone, which it does when it starts."""
    deadline = time.time() + 120
    while time.time() < deadline:
        if in_agent(engine, project, name, f"cd {CLONE} && git rev-parse --verify -q HEAD >/dev/null").returncode == 0:
            return name
        time.sleep(1)
    pytest.fail(f"{name} has no clone after 2 minutes:\n{engine.run('logs', engine.instance(project.name, name).name).stderr[-3000:]}")


def spawned(project, engine, template, name, *args):
    assert project.spawn(template, name, *args) == name
    return cloned(project, engine, name)


def base_git(engine, project, *args):
    quoted = " ".join("'" + a.replace("'", "'\\''") + "'" for a in args)
    result = engine.in_volumes({project.base_volume("tree"): "/b"}, f"git config --global --add safe.directory '*' && git {quoted}", workdir="/b")
    assert result.returncode == 0, result.stderr
    return result.stdout.strip()


def activities(project, name):
    rows = [json.loads(line) for line in project.ok("events").stdout.splitlines() if line.startswith("{")]
    return [e["text"] for e in rows if e["type"] == "activity" and e.get("agent_name") == name]


def github_audit(project, engine, agent):
    """What the proxy logged of github.com for one agent: the log names agents by instance id."""
    agent_id = engine.instance(project.name, agent).labels[f"{LABEL_PREFIX}instance-id"]
    events = [json.loads(line) for line in project.ok("proxy log").stdout.splitlines() if line.startswith("{")]
    return [e for e in events if e.get("host") == "github.com" and e.get("agent_id") == agent_id]


def test_a_clone_is_a_directory_of_the_instances_home_and_nothing_is_mounted_for_it(sandbox, engine):
    p = sandbox
    first, second = spawned(p, engine, "coder", "c1"), spawned(p, engine, "coder", "c2")

    container = engine.instance(p.name, first)
    mounts = {m["Destination"]: m for m in container.raw["Mounts"] if m["Type"] == "volume"}
    assert mounts["/home/agent"]["Name"] == p.home_volume(first), "the clone is in the instance's home"
    assert not any(d.startswith(WORKSPACE) for d in mounts), f"a clone mounts nothing of its own: {sorted(mounts)}"
    assert not engine.volume_exists(f"{p.name}_ws.repo.clone.{first}"), "a clone has no volume of its own"
    assert not engine.volume_exists(p.base_volume("repo")), "and there is no base: the agent clones the remote"
    assert container.raw["Config"]["WorkingDir"] == WORKSPACE, "the container starts at the workspace root, where the clone will be"
    env = dict(e.split("=", 1) for e in container.raw["Config"]["Env"])
    assert env["EGZO_WORKDIR"] == CLONE, "and the harness works in the clone"
    assert "preparing" in activities(p, first), "the agent shows as preparing while it clones"

    assert in_clone(engine, p, first, "git branch --show-current") == f"egzo/{first}"
    assert in_clone(engine, p, first, "git rev-parse --is-shallow-repository") == "false", "a full clone"
    assert in_clone(engine, p, first, "git rev-parse HEAD") == in_clone(engine, p, first, "git rev-parse refs/remotes/origin/HEAD"), \
        "from the remote's default branch"
    assert in_clone(engine, p, first, "ls") != "", "with its files checked out"
    assert in_clone(engine, p, first, "git status --porcelain") == ""
    assert in_clone(engine, p, first, "git remote get-url origin") == REPO, "origin is the remote"
    in_clone(engine, p, first, "git fetch -q origin")  # through the proxy, as the agent

    in_clone(engine, p, first, f"{COMMIT} mine && git tag mine && git branch extra && git config egzo.spec planted && echo x > wip")
    assert "mine" not in in_clone(engine, p, second, "git log --format=%s --all")
    assert in_clone(engine, p, second, "git tag") == ""
    assert "extra" not in in_clone(engine, p, second, "git branch --all")
    assert in_agent(engine, p, second, f"cd {CLONE} && git config egzo.spec").returncode != 0
    assert in_agent(engine, p, second, f"test -e {CLONE}/wip").returncode != 0
    assert "mine" not in base_git(engine, p, "log", "--format=%s", "--all"), "nor any base: egzo takes nothing back"

    both = spawned(p, engine, "both", "c3")  # one agent, one workspace of each layout
    volumes = {m["Destination"]: m["Name"] for m in engine.instance(p.name, both).raw["Mounts"] if m["Type"] == "volume"}
    assert volumes["/home/agent"] == p.home_volume(both) and CLONE not in volumes, "the clone is in the home, unmounted"
    assert volumes[f"{WORKSPACE}/tree/c3"] == p.worktree_volume("tree", both) and volumes[f"{WORKSPACE}/tree/.base"] == p.base_volume("tree")


def test_an_instance_is_told_its_own_clone_and_to_share_work_by_pushing_and_nothing_of_a_shared_base(sandbox, engine):
    p = sandbox
    name = spawned(p, engine, "coder", "told")
    env = dict(e.split("=", 1) for e in engine.instance(p.name, name).raw["Config"]["Env"])
    assert json.loads(env["EGZO_WORKSPACE_INFO"]) == [
        {"name": "repo", "kind": "git", "path": CLONE, "mode": "rw", "branch": "egzo/told", "layout": "clone", "origin": REPO},
    ]
    told = in_agent(engine, p, name, "cat /tmp/egzo/instructions.md")
    assert told.returncode == 0, told.stderr
    text = told.stdout
    for needed in (f"{CLONE}: your own full git clone", "egzo/told", "push", "origin",
                   "Your files:", "People cannot open any file you write"):
        assert needed in text, f"{needed!r} is not in what the agent is told:\n{text}"
    assert f"{CLONE} (" not in text, "a clone is not listed as a place a person can open"
    for unwanted in ("worktree", "prune", "share its base", "git show", ".base"):
        assert unwanted not in text, f"an agent in clone mode is told about {unwanted!r}:\n{text}"


def test_a_removed_instances_clone_goes_with_its_home_and_a_new_instance_clones_again(sandbox, engine):
    p = sandbox
    name = spawned(p, engine, "coder", "keep")
    in_clone(engine, p, name, f"{COMMIT} 'not pushed' && echo 'not committed' > wip")

    p.ok(f"agent stop {name}")
    p.ok(f"agent start {name}")
    cloned(p, engine, name)
    assert in_clone(engine, p, name, "git log -1 --format=%s") == "not pushed", "a restart leaves the clone as it is"
    assert in_clone(engine, p, name, "cat wip") == "not committed"

    p.ok(f"agent rm --force {name}")
    assert engine.instance(p.name, name) is None
    assert not engine.volume_exists(p.home_volume(name)), "rm deletes the home, and the clone with it"

    spawned(p, engine, "coder", name)  # the name is free: nothing of the instance is left
    assert in_clone(engine, p, name, "git log -1 --format=%s") != "not pushed", "a new instance clones the remote again"
    assert in_agent(engine, p, name, f"test -e {CLONE}/wip").returncode != 0


def test_reuse_takes_up_the_clone_and_the_worktree_after_the_template_changed(sandbox, engine, egzo):
    p = sandbox
    tree = f"{WORKSPACE}/tree/back"
    spawned(p, engine, "both", "back")
    in_clone(engine, p, "back", f"{COMMIT} 'not pushed' && echo 'not committed' > wip")
    made = in_agent(engine, p, "back", f"cd {tree} && {COMMIT} 'in the tree' && echo 'in the tree' > wip && echo mine > /home/agent/note")
    assert made.returncode == 0, made.stderr
    p.ok("agent rm --force --keep-data back")

    try:
        p.up(document(engine.session_image(egzo.binary), V="2"))
        p.ok("agent spawn both back --reuse", timeout=300)
        assert in_agent(engine, p, "back", "echo $V").stdout == "2\n", "the template is the new one"
        cloned(p, engine, "back")
        assert in_clone(engine, p, "back", "git log -1 --format=%s && cat wip") == "not pushed\nnot committed"
        assert in_agent(engine, p, "back", f"cd {tree} && git log -1 --format=%s && cat wip /home/agent/note").stdout == "in the tree\nin the tree\nmine\n"
    finally:
        p.retire()
        p.up(document(engine.session_image(egzo.binary)))


def test_an_automatic_name_is_free_once_the_home_of_the_instance_is_gone(sandbox, engine):
    p = sandbox
    first = p.spawn("coder")
    assert first == "coder-1"
    p.ok(f"agent rm --force {first}")
    assert p.spawn("coder") == "coder-1", "a clone in a deleted home holds no name"


def test_a_half_made_clone_is_made_again(sandbox, engine):
    p = sandbox
    name = spawned(p, engine, "coder", "half")
    p.ok(f"agent stop {name}")
    broken = engine.in_volumes({p.home_volume(name): "/w"}, f"rm -rf /w/workspace/repo/.git/* && mkdir /w/workspace/repo/.git/objects && echo left > /w/workspace/repo/stray")
    assert broken.returncode == 0, broken.stderr
    p.ok(f"agent start {name}")
    cloned(p, engine, name)
    assert in_clone(engine, p, name, "git branch --show-current") == f"egzo/{name}"
    assert in_clone(engine, p, name, "git status --porcelain") == "", "what was left of it is gone"


def test_up_says_when_a_clone_workspaces_remote_cannot_be_read(sandbox, engine, egzo):
    p = sandbox
    broken = "https://code.test/team/repo.git"  # .test is reserved, and the egress profile does not allow it either
    replacement = document(engine.session_image(egzo.binary))
    replacement["workspaces"]["bad"] = {"git": {"url": broken, "layout": "clone"}}
    replacement["agents"]["lonely"] = custom(engine.session_image(egzo.binary), workspaces=["bad"], env={"FAKE_TUI": "cat"})
    try:
        up = p.up(replacement)
        assert "bad" in up.stderr and "egress" in up.stderr, "up says the remote cannot be read:\n" + up.stderr
    finally:
        p.up(document(engine.session_image(egzo.binary)))  # the project the other specs of this module describe


def test_spawn_does_no_git_work_for_a_clone_and_the_agent_clones_the_remote_itself(sandbox, engine):
    p = sandbox
    # a clone workspace: no base at `up`, no fetch at spawn, one clone as the instance when it starts
    name = spawned(p, engine, "coder", "own")
    assert not engine.volume_exists(p.base_volume("repo")), "`up` makes no base for a clone workspace"
    assert github_audit(p, engine, name), "the clone goes to the remote through the proxy, as the instance"

    # a worktree workspace is unchanged: `up` clones the base, spawn fetches into it as the instance unless told not to
    assert p.spawn("tree", "fetcher") == "fetcher"
    assert github_audit(p, engine, "fetcher"), "the fetch into the base goes through the proxy as the instance"
    quiet = p.spawn("tree", "quiet", "--no-fetch")
    assert not github_audit(p, engine, quiet), "--no-fetch does not touch the network"
    assert in_agent(engine, p, quiet, f"test -e {WORKSPACE}/tree/quiet/README || test -d {WORKSPACE}/tree/quiet/.git").returncode == 0, \
        "the worktree is made all the same"
