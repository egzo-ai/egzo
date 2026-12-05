# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Git workspaces in clone mode (`git: {url: ..., layout: clone}`): each instance has a full clone of its own, and nothing of one
agent is mounted in another.

    <project>_ws.repo.base            the base clone, made by `up`, mounted by the control sidecar alone (at /git/repo)
    <project>_ws.repo.clone.coder-1   the clone of the instance coder-1, mounted at /workspace/repo

`spawn` fetches into the base, as the instance, and makes the branch egzo/<instance> there. The agent clones that branch itself when
it starts (`egzo agent run`, the entrypoint of every harness image) from the control sidecar, which serves the base over git's HTTP
protocol at http://control:7777/git/repo with the agent's own token, and takes a push to refs/heads/egzo/<the agent> only. That is
how agents hand work over: push their branch, fetch another's.

The agents run the session image (`egzo agent run` with git), so their clone is made as in a harness image. One project is up for
the module; each spec spawns names of its own, since the branches of removed instances stay in the base."""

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


def spawned(project, engine, template, name, *args):
    """Spawn an instance and wait until its clone is there: the agent makes it when it starts."""
    assert project.spawn(template, name, *args) == name
    deadline = time.time() + 120
    while time.time() < deadline:
        if in_agent(engine, project, name, "test -e /workspace/repo/.git").returncode == 0:
            return name
        time.sleep(1)
    pytest.fail(f"{name} has no clone after 2 minutes:\n{engine.run('logs', engine.instance(project.name, name).name).stderr[-3000:]}")


def base_git(engine, project, *args):
    quoted = " ".join("'" + a.replace("'", "'\\''") + "'" for a in args)
    result = engine.in_volumes({project.base_volume("repo"): "/b"}, f"git config --global --add safe.directory '*' && git {quoted}", workdir="/b")
    assert result.returncode == 0, result.stderr
    return result.stdout.strip()


def test_two_instances_have_clones_of_their_own_and_nothing_one_does_reaches_the_other(sandbox, engine):
    p = sandbox
    first, second = spawned(p, engine, "coder", "c1"), spawned(p, engine, "coder", "c2")

    container = engine.instance(p.name, first)
    volumes = {m["Destination"]: m["Name"] for m in container.raw["Mounts"] if m["Type"] == "volume"}
    assert volumes["/workspace/repo"] == clone_volume(p, first), "the agent's own clone, at the workspace's path"
    assert p.base_volume("repo") not in volumes.values(), "no agent mounts the base in clone mode"
    assert not any(second in name for name in volumes.values()), "never another instance's clone"
    assert container.raw["Config"]["WorkingDir"] == "/workspace/repo"
    [volume] = [r for r in engine.resources(p.name) if r.name == clone_volume(p, first)]
    labels = {k.removeprefix(LABEL_PREFIX): v for k, v in volume.labels.items()}
    assert (labels["kind"], labels["workspace"], labels["instance"]) == ("workspace", "repo", first)

    control = engine.inspect(f"{p.name}-control-1")
    assert {m["Destination"]: m["Name"] for m in control["Mounts"] if m["Type"] == "volume"}.get("/git/repo") == p.base_volume("repo"), \
        "the control sidecar mounts the base it serves"

    assert in_clone(engine, p, first, "git branch --show-current") == f"egzo/{first}"
    assert in_clone(engine, p, first, "git rev-parse --is-shallow-repository") == "false", "a full clone"
    assert in_clone(engine, p, first, "ls") != "", "with its files checked out"
    assert in_clone(engine, p, first, "git remote get-url origin") == "http://control:7777/git/repo"
    config = in_clone(engine, p, first, "cat .git/config")
    assert engine.instance(p.name, first).raw["Config"]["Env"] and not [
        e for e in engine.instance(p.name, first).raw["Config"]["Env"]
        if e.startswith("EGZO_TOKEN=") and e.split("=", 1)[1] in config
    ], "the agent's token is not written in its clone"

    in_clone(engine, p, first, f"{COMMIT} mine && git tag mine && git branch extra && git config egzo.spec planted && echo x > wip")
    assert "mine" not in in_clone(engine, p, second, "git log --format=%s --all")
    assert in_clone(engine, p, second, "git tag") == ""
    assert "extra" not in in_clone(engine, p, second, "git branch --all")
    assert in_agent(engine, p, second, "cd /workspace/repo && git config egzo.spec").returncode != 0
    assert in_agent(engine, p, second, "test -e /workspace/repo/wip").returncode != 0
    assert "mine" not in base_git(engine, p, "log", "--format=%s", "--all"), "nor the base, until it is pushed"

    both = spawned(p, engine, "both", "c3")  # one agent, one workspace of each layout
    volumes = {m["Destination"]: m["Name"] for m in engine.instance(p.name, both).raw["Mounts"] if m["Type"] == "volume"}
    assert volumes["/workspace/repo"] == clone_volume(p, both)
    assert volumes["/workspace/tree/c3"] == p.worktree_volume("tree", both) and volumes["/workspace/tree/.base"] == p.base_volume("tree")
    assert p.base_volume("repo") not in volumes.values()


def test_an_agent_hands_work_over_by_pushing_its_own_branch_to_control_and_may_push_nothing_else(sandbox, engine):
    p = sandbox
    giver, taker = spawned(p, engine, "coder", "give"), spawned(p, engine, "coder", "take")
    main = base_git(engine, p, "rev-parse", "refs/remotes/origin/HEAD")
    in_clone(engine, p, giver, f"{COMMIT} 'handed over'")
    pushed = in_agent(engine, p, giver, f"cd /workspace/repo && git push origin egzo/{giver}")
    assert pushed.returncode == 0, pushed.stderr
    assert base_git(engine, p, "log", "-1", "--format=%s", f"egzo/{giver}") == "handed over", "the push reaches the base"

    in_clone(engine, p, taker, f"git fetch -q origin egzo/{giver}")
    assert in_clone(engine, p, taker, "git log -1 --format=%s FETCH_HEAD") == "handed over", "another agent reads it by fetching the branch"

    for refspec in (f"egzo/{giver}:main", f"egzo/{giver}:egzo/{taker}", f"egzo/{giver}:refs/tags/v9", f":egzo/{giver}"):
        refused = in_agent(engine, p, giver, f"cd /workspace/repo && git push origin {refspec}")
        assert refused.returncode != 0, f"the push {refspec} was taken"
        assert f"egzo/{giver}" in refused.stderr, f"the refusal names the agent's own branch:\n{refused.stderr}"
    assert base_git(engine, p, "rev-parse", f"egzo/{taker}") != base_git(engine, p, "rev-parse", f"egzo/{giver}")
    assert base_git(engine, p, "tag") == "" and base_git(engine, p, "rev-parse", "refs/remotes/origin/HEAD") == main
    assert base_git(engine, p, "log", "-1", "--format=%s", f"egzo/{giver}") == "handed over", "nor deleted"


def test_an_instance_is_told_its_own_clone_and_the_push_handover_and_nothing_of_a_shared_base(sandbox, engine):
    p = sandbox
    name = spawned(p, engine, "coder", "told")
    env = dict(e.split("=", 1) for e in engine.instance(p.name, name).raw["Config"]["Env"])
    assert json.loads(env["EGZO_WORKSPACE_INFO"]) == [
        {"name": "repo", "kind": "git", "path": "/workspace/repo", "mode": "rw", "branch": "egzo/told", "layout": "clone",
         "origin": "http://control:7777/git/repo"},
    ]
    told = in_agent(engine, p, name, "cat /tmp/egzo/instructions.md")
    assert told.returncode == 0, told.stderr
    text = told.stdout
    for needed in ("/workspace/repo: your own full git clone", "git push origin egzo/told", "git fetch origin egzo/<its name>"):
        assert needed in text, f"{needed!r} is not in what the agent is told:\n{text}"
    for unwanted in ("worktree", "prune", "share its base"):
        assert unwanted not in text, f"an agent in clone mode is told about {unwanted!r}:\n{text}"


def test_a_removed_instances_work_survives_in_its_kept_clone_and_on_its_branch_and_reuse_continues_it(sandbox, engine):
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

    in_clone(engine, p, name, f"git push -q origin egzo/{name}")
    p.ok(f"agent rm --force --worktrees {name}")
    assert not engine.volume_exists(clone_volume(p, name)), "--worktrees deletes the clone"
    assert base_git(engine, p, "log", "-1", "--format=%s", f"egzo/{name}") == "not pushed", "what was pushed stays on the branch"
    again = p.sh(f"agent spawn coder {name}", timeout=400)
    assert again.returncode != 0 and f"egzo/{name}" in again.stderr and "--reuse" in again.stderr
    spawned(p, engine, "coder", name, "--reuse")
    assert in_clone(engine, p, name, "git log -1 --format=%s") == "not pushed", "a new clone continues the branch"

    p.ok(f"agent rm --force --worktrees {name}")
    first = p.spawn("coder")
    p.ok(f"agent rm --force --worktrees {first}")
    number = int(first.rsplit("-", 1)[1])
    assert p.spawn("coder") == f"coder-{number + 1}", "an automatic name skips the one a branch was left under"


def github_audit(project, agent):
    events = [json.loads(line) for line in project.ok("proxy log").stdout.splitlines() if line.startswith("{")]
    return [e for e in events if e.get("host") == "github.com" and e.get("agent") == agent]


def test_spawn_fetches_into_the_base_as_the_instance_unless_told_not_to(sandbox, engine):
    p = sandbox
    fetched = spawned(p, engine, "coder", "fetcher")
    assert github_audit(p, fetched), "the fetch into the base goes through the proxy as the instance"
    quiet = spawned(p, engine, "coder", "quiet", "--no-fetch")
    assert in_clone(engine, p, quiet, "git branch --show-current") == "egzo/quiet"
    assert not github_audit(p, quiet), "--no-fetch does not touch the network"
