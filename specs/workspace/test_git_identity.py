# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Commit identity: a hub spawn gives an agent of a template with a git workspace its owner's git user.name and user.email
through GIT_CONFIG_COUNT (never the repository's own config), and its instructions say whether it may add a Co-authored-by:
trailer. An agent-spawned child inherits its parent's identity and choice; a template without a git workspace
gets none, unless it can spawn one that has: it then only passes the identity on."""

import pytest

from agentapi import Agent
from conftest import LABEL_PREFIX
from hubkit import eventually
from support import agent, spec

REPO = "https://example.invalid/repo.git"
WORKTREE = "/home/agent/workspace/repo"


def document(engine, egzo, fake_hub):
    image = engine.session_image(egzo.binary)
    return spec(
        hub={"url": fake_hub.url, "ca": str(fake_hub.ca)},
        egress={"default": {"allow": ["github.com"]}},
        workspaces={"repo": {"git": {"url": REPO}}},
        agents={
            "coder": agent(harness="custom", image=image, workspaces=["repo"], spawns=["self"]),
            "plain": agent(harness="custom", image=image),
            "planner": agent(harness="custom", image=image, spawns=["coder"]),
        },
    )


def seed_base(engine, project):
    """A base clone for the workspace, made here rather than cloned from a remote, so these specs need no network. It is the
    volume `egzo project up` would have made, with a README on main and origin/HEAD, owned by the agents' user."""
    volume = f"{project.name}_ws.repo.base"
    labels = [f"{LABEL_PREFIX}{key}={value}" for key, value in {
        "project": project.name, "service": "repo", "kind": "workspace", "workspace": "repo", "created-by": "egzo/dev",
    }.items()]
    command = ["volume", "create"]
    for label in labels:
        command += ["--label", label]
    created = engine.run(*command, volume)
    assert created.returncode == 0, created.stderr
    seeded = engine.in_volumes(
        {volume: "/w"},
        "set -e; mkdir -p /tmp/seed && cd /tmp/seed && git init -q -b main && git config user.name seed && "
        "git config user.email seed@localhost && echo hi > README && git add README && git commit -qm seed && "
        "git clone -q --no-checkout /tmp/seed /w && git -C /w remote set-url origin " + REPO + " && "
        f"chown -R {engine.uid}:{engine.gid} /w",
    )
    assert seeded.returncode == 0, seeded.stderr


@pytest.fixture(scope="module")
def linked(shared_project, engine, egzo, fake_hub):
    seed_base(engine, shared_project)
    shared_project.write(document(engine, egzo, fake_hub))
    result = shared_project.up()
    assert "warning: workspace" not in result.stderr, result.stderr
    shared_project.ok("project register", input=fake_hub.code("alice") + "\n")
    return shared_project


def in_agent(engine, project, name, command):
    return engine.exec(engine.instance(project.name, name).name, "sh", "-c", command)


def env(engine, project, name):
    return dict(item.split("=", 1) for item in engine.instance(project.name, name).raw["Config"]["Env"])


def labels(engine, project, name):
    return engine.instance(project.name, name).labels


def instructions(engine, project, name):
    result = in_agent(engine, project, name, "cat /tmp/egzo/instructions.md")
    assert result.returncode == 0, result.stderr
    return result.stdout


def commit_as(engine, project, name):
    result = in_agent(
        engine, project, name,
        f"cd {WORKTREE}/{name} && echo x > new && git add new && git commit -qm x && "
        "git log -1 --format='%an|%ae|%cn|%ce'",
    )
    assert result.returncode == 0, result.stderr
    return result.stdout.strip()


def test_a_hub_spawn_sets_the_owner_as_git_identity_through_the_environment_and_tells_the_agent(linked, engine, fake_hub):
    p = linked
    fake_hub.must(p.name, "spawn", Template="coder", Name="ada", Actor="user:7", StarterName="Ada",
                  GitName="Ada Lovelace", GitEmail="ada@example.com", GitCoAuthor=True)

    assert labels(engine, p, "ada")[f"{LABEL_PREFIX}agent.git.name"] == "Ada Lovelace"
    assert labels(engine, p, "ada")[f"{LABEL_PREFIX}agent.git.email"] == "ada@example.com"
    assert labels(engine, p, "ada")[f"{LABEL_PREFIX}agent.git.coauthor"] == "1"
    e = env(engine, p, "ada")
    assert (e["GIT_CONFIG_COUNT"], e["GIT_CONFIG_KEY_0"], e["GIT_CONFIG_VALUE_0"], e["GIT_CONFIG_KEY_1"], e["GIT_CONFIG_VALUE_1"]) == \
        ("2", "user.name", "Ada Lovelace", "user.email", "ada@example.com")
    assert (e["EGZO_GIT_NAME"], e["EGZO_GIT_EMAIL"], e["EGZO_GIT_COAUTHOR"]) == ("Ada Lovelace", "ada@example.com", "1")
    assert commit_as(engine, p, "ada") == "Ada Lovelace|ada@example.com|Ada Lovelace|ada@example.com"
    local = in_agent(engine, p, "ada", f"cd {WORKTREE}/ada && git config --local --get user.name")
    assert local.returncode != 0 and local.stdout.strip() == "", "the repository's own config is untouched"

    told = instructions(engine, p, "ada")
    assert "Ada Lovelace <ada@example.com>" in told
    assert "Commit under that identity and do not change or override it." in told
    assert "You may add a Co-authored-by: trailer" in told

    on_hub = next(a for a in fake_hub.must(p.name, "project")["Agents"] if a["Name"] == "ada")
    assert (on_hub["GitName"], on_hub["GitEmail"], on_hub["GitCoAuthor"]) == ("Ada Lovelace", "ada@example.com", True)
    p.ok("agent rm --force ada")


def test_with_the_coauthor_box_unchecked_the_instructions_forbid_the_trailer_and_commit_identity_still_applies(linked, engine, fake_hub):
    p = linked
    fake_hub.must(p.name, "spawn", Template="coder", Name="grace", Actor="user:7",
                  GitName="Grace Hopper", GitEmail="grace@example.com", GitCoAuthor=False)
    assert f"{LABEL_PREFIX}agent.git.coauthor" not in labels(engine, p, "grace")
    assert env(engine, p, "grace")["EGZO_GIT_COAUTHOR"] == "0"
    assert commit_as(engine, p, "grace") == "Grace Hopper|grace@example.com|Grace Hopper|grace@example.com"
    told = instructions(engine, p, "grace")
    assert "Grace Hopper <grace@example.com>" in told
    assert "Do not add a Co-authored-by: trailer" in told
    assert "You may add a Co-authored-by" not in told
    p.ok("agent rm --force grace")


def test_an_agent_spawned_by_an_agent_inherits_its_identity_and_coauthor_choice(linked, engine, fake_hub):
    p = linked
    fake_hub.must(p.name, "spawn", Template="coder", Name="parent", Actor="user:7",
                  GitName="Ada Lovelace", GitEmail="ada@example.com", GitCoAuthor=False)
    parent = Agent(engine, p, "parent")
    called = parent.tool("spawn_agent", template="coder", name="child", subject="x", task="do it")
    assert not called.get("isError"), called
    assert eventually(lambda: [e["Text"] for e in fake_hub.feed(p.name, "events")
                               if e["Type"] == "message" and e["Actor"] == "egzo" and "Spawned child" in e["Text"]], seconds=90)
    assert labels(engine, p, "child")[f"{LABEL_PREFIX}agent.git.name"] == "Ada Lovelace"
    assert labels(engine, p, "child")[f"{LABEL_PREFIX}agent.git.email"] == "ada@example.com"
    assert f"{LABEL_PREFIX}agent.git.coauthor" not in labels(engine, p, "child")
    assert commit_as(engine, p, "child") == "Ada Lovelace|ada@example.com|Ada Lovelace|ada@example.com"
    told = instructions(engine, p, "child")
    assert "Ada Lovelace <ada@example.com>" in told and "Do not add a Co-authored-by: trailer" in told
    p.ok("agent rm --force child parent")


def test_an_agent_without_a_git_workspace_passes_the_identity_on_to_one_it_spawns(linked, engine, fake_hub):
    p = linked
    fake_hub.must(p.name, "spawn", Template="planner", Name="plan", Actor="user:7",
                  GitName="Ada Lovelace", GitEmail="ada@example.com", GitCoAuthor=True)
    # it holds the identity, and neither its git nor its instructions have it
    assert labels(engine, p, "plan")[f"{LABEL_PREFIX}agent.git.email"] == "ada@example.com"
    e = env(engine, p, "plan")
    assert "GIT_CONFIG_COUNT" not in e and "EGZO_GIT_NAME" not in e
    assert "Ada Lovelace" not in instructions(engine, p, "plan")
    called = Agent(engine, p, "plan").tool("spawn_agent", template="coder", name="planned", subject="x", task="do it")
    assert not called.get("isError"), called
    assert eventually(lambda: [e["Text"] for e in fake_hub.feed(p.name, "events")
                               if e["Type"] == "message" and e["Actor"] == "egzo" and "Spawned planned" in e["Text"]], seconds=90)
    assert commit_as(engine, p, "planned") == "Ada Lovelace|ada@example.com|Ada Lovelace|ada@example.com"
    assert "You may add a Co-authored-by: trailer" in instructions(engine, p, "planned")
    p.ok("agent rm --force planned plan")


def test_a_template_without_a_git_workspace_gets_no_identity_and_a_malformed_one_is_refused(linked, engine, fake_hub):
    p = linked
    fake_hub.must(p.name, "spawn", Template="plain", Name="no-git", Actor="user:7",
                  GitName="Ada Lovelace", GitEmail="ada@example.com", GitCoAuthor=True)
    assert f"{LABEL_PREFIX}agent.git.name" not in labels(engine, p, "no-git")
    e = env(engine, p, "no-git")
    assert "GIT_CONFIG_COUNT" not in e and "EGZO_GIT_NAME" not in e
    assert "Ada Lovelace" not in instructions(engine, p, "no-git")
    p.ok("agent rm --force no-git")

    for fields in (
        {"GitName": "Ada"},
        {"GitName": "Ada\nLovelace", "GitEmail": "ada@example.com"},
        {"GitName": "Ada", "GitEmail": "not-an-address"},
    ):
        answer = fake_hub.verb(p.name, "spawn", Template="coder", Name="bad", Actor="user:7", **fields)
        assert answer["error"], f"{fields} was accepted"
    assert "bad" not in p.instance_names()
