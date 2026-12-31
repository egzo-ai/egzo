# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""What removed agents left, as a hub handles it through the link (docs/reference/hub-link.md, "Removed agents"): `removed` lists it, `prune`
deletes that of one name, `remove` keeps it with `KeepData`, and `spawn` takes it up with `Reuse`. The rules are those of the CLI
(agent/test_agent_removed.py).

The hub is fixtures/fakehub, core's real hub side of the protocol."""

import pytest

from agentapi import Agent
from hubkit import eventually
from support import custom, spec

TIMEOUT = 30


@pytest.fixture(scope="module")
def linked(shared_project, engine, fake_hub):
    p = shared_project
    p.up(spec(hub={"url": fake_hub.url, "ca": str(fake_hub.ca)}, egress={"default": {"allow": ["example.com"]}},
              workspaces={"notes": {}}, agents={"coder": custom(engine.agent_image(), workspaces=["notes"])}))
    p.ok("project register", input=fake_hub.code("alice") + "\n")
    assert eventually(lambda: fake_hub.verb(p.name, "project").get("result") is not None, seconds=TIMEOUT), "the link never came"
    return p


@pytest.fixture(autouse=True)
def start_from_no_instance(linked):
    linked.retire()
    yield


def left_under(hub, project, name):
    return {left["Name"]: left for left in hub.must(project.name, "removed")}.get(name)


def spawned_and_removed(hub, project, engine, name):
    """An agent a hub user spawned and removed with its data kept; it left a file in its home."""
    hub.must(project.name, "spawn", Template="coder", Name=name, Actor="user:7")
    done = engine.exec(project.container(name), "sh", "-c", "echo mine > /home/agent/note")
    assert done.returncode == 0, done.stderr
    hub.must(project.name, "remove", Agent=Agent(engine, project, name).id, KeepData=True)
    assert engine.instance(project.name, name) is None


def test_a_removal_that_keeps_the_data_leaves_it_listed_with_who_made_the_agent(linked, fake_hub, engine):
    spawned_and_removed(fake_hub, linked, engine, "kept")
    left = left_under(fake_hub, linked, "kept")
    assert left["Template"] == "coder" and left["Actor"] == "user:7"
    assert {"Kind": "home", "Name": linked.home_volume("kept")} in left["Items"]


def test_a_removal_deletes_the_data_unless_told_to_keep_it(linked, fake_hub, engine):
    fake_hub.must(linked.name, "spawn", Template="coder", Name="plain", Actor="user:7")
    fake_hub.must(linked.name, "remove", Agent=Agent(engine, linked, "plain").id)
    assert left_under(fake_hub, linked, "plain") is None


def test_a_spawn_under_a_name_that_has_data_is_refused_until_it_reuses_it(linked, fake_hub, engine):
    spawned_and_removed(fake_hub, linked, engine, "again")
    refused = fake_hub.verb(linked.name, "spawn", Template="coder", Name="again", Actor="user:8")
    assert "left data" in (refused.get("error") or ""), refused
    assert engine.instance(linked.name, "again") is None
    fake_hub.must(linked.name, "spawn", Template="coder", Name="again", Actor="user:8", Reuse=True)
    assert engine.exec(linked.container("again"), "cat", "/home/agent/note").stdout.strip() == "mine"
    assert left_under(fake_hub, linked, "again") is None, "an agent's own data is not left data"


def test_prune_deletes_the_data_of_one_name_and_nothing_of_an_agent_that_exists(linked, fake_hub, engine):
    spawned_and_removed(fake_hub, linked, engine, "one")
    spawned_and_removed(fake_hub, linked, engine, "two")
    fake_hub.must(linked.name, "prune", Name="one")
    assert left_under(fake_hub, linked, "one") is None and left_under(fake_hub, linked, "two")

    fake_hub.must(linked.name, "spawn", Template="coder", Name="two", Actor="user:7", Reuse=True)
    refused = fake_hub.verb(linked.name, "prune", Name="two")
    assert "there is an agent" in (refused.get("error") or ""), refused
    assert engine.exec(linked.container("two"), "cat", "/home/agent/note").stdout.strip() == "mine"
    assert "no agent's name" in (fake_hub.verb(linked.name, "prune", Name="../x").get("error") or "")
