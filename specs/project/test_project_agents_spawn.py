# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Agents spawn agents (#302). A template lists what its agents may spawn (`spawns:`, other templates or `self`); an agent asks the
control sidecar with the MCP tool spawn_agent, and the project's link, which holds the engine, spawns. The new agent belongs to the agent
that asked: its actor is agent:<parent>, its principal (`ai.egzo.principal`) the parent's, copied down the tree, and only its parent
operates it. The task reaches it as a request from the parent, and the hub hears of the spawn through the events feed. Agents never get
the engine.

The hub here is fixtures/fakehub, core's real hub side of the protocol."""

import json

import pytest

from agentapi import ID, Agent
from conftest import LABEL_PREFIX
from hubkit import eventually
from support import agent, spec


def document(engine, egzo, hub):
    image = engine.session_image(egzo.binary)
    # worker fetches and resolves the messages a line typed into it names (fixtures/fake-tui.sh, mode reporting)
    worker = agent(harness="custom", image=image, env={"FAKE_TUI": "reporting"}, inject={"human_quiet": "1s", "ack_timeout": "20s", "idle_signal": "state"})
    return spec(hub={"url": hub.url, "ca": str(hub.ca)}, agents={
        "lead": agent(harness="custom", image=image, env={"FAKE_TUI": "cat"}, spawns=["self", "worker"]),
        "worker": worker,
    })


@pytest.fixture(scope="module")
def tree(shared_project, engine, egzo, fake_hub):
    """A linked project, registered, with an agent `boss`, of the template lead, a hub user (user:7) started."""
    shared_project.write(document(engine, egzo, fake_hub))
    shared_project.ok("project up")
    shared_project.ok("project register", input=fake_hub.code("alice") + "\n")
    fake_hub.must(shared_project.name, "spawn", Template="lead", Name="boss", Actor="user:7")
    return shared_project


def tool(caller, name, /, **arguments):
    """An MCP tool call that may wait on the link: the structured result, or the error's text."""
    result = caller.mcp("tools/call", {"name": name, "arguments": arguments}, seconds=60)["result"]
    if result.get("isError"):
        return None, result["content"][0]["text"]
    return result["structuredContent"], None


def spawn(caller, template, name, task="list the open issues and tell me"):
    return tool(caller, "spawn_agent", template=template, name=name, subject="Open issues", task=task)


def labels(engine, project, name):
    return engine.instance(project.name, name).labels


def hub_agent(hub, project, name):
    return next(a for a in hub.must(project.name, "project")["Agents"] if a["Name"] == name)


def test_an_agent_spawns_a_template_its_own_lists_and_the_child_gets_the_task_from_it_and_answers_it(tree, fake_hub, engine):
    lead = Agent(engine, tree, "boss")
    spawned, error = spawn(lead, "worker", "w1")
    assert error is None and spawned["agent"] == "w1" and ID.match(spawned["task"]), (spawned, error)

    child = labels(engine, tree, "w1")
    assert (child[f"{LABEL_PREFIX}actor"], child[f"{LABEL_PREFIX}principal"]) == ("agent:boss", "user:7"), \
        "the child is the parent's, and works for whom the parent works for"
    assert labels(engine, tree, "boss")[f"{LABEL_PREFIX}principal"] == "user:7", "an agent a person started works for them"
    row = next(r for r in json.loads(tree.ok("ps --json").stdout) if r["name"] == "w1")
    assert row["actor"] == "agent:boss", "ps shows the parent"

    messages = lambda: [e for e in fake_hub.feed(tree.name, "events") if e["Type"] == "message"]
    sent = eventually(lambda: [m for m in messages() if m["ID"] == spawned["task"]])
    assert (sent[0]["Actor"], sent[0]["To"], sent[0]["Kind"], sent[0]["Text"]) == ("agent:boss", "agent:w1", "request", "list the open issues and tell me")
    answered = eventually(lambda: [m for m in messages() if m["Kind"] == "resolution" and m["Re"] == spawned["task"]], seconds=90)
    assert answered[0]["To"] == "agent:boss", "the child answers its parent"

    on_hub = eventually(lambda: hub_agent(fake_hub, tree, "w1"))
    assert (on_hub["Actor"], on_hub["Principal"]) == ("agent:boss", "user:7"), "the hub sees whose it is"
    audit = eventually(lambda: [e for e in fake_hub.feed(tree.name, "events") if e["Type"] == "agent.spawn" and e["Agent"] == "w1"])
    assert (audit[0]["Actor"], audit[0]["Text"]) == ("agent:boss", "worker"), "the hub hears of the spawn, to record it"


def test_a_template_spawns_only_what_it_lists_and_self_is_another_of_its_own(tree, engine):
    lead = Agent(engine, tree, "boss")
    _, refused = spawn(lead, "nothing-like-it", "x1")
    assert "may spawn only self, worker" in refused, refused
    spawned, error = spawn(lead, "self", "lead-clone")
    assert error is None and spawned["agent"] == "lead-clone", error
    assert labels(engine, tree, "lead-clone")[f"{LABEL_PREFIX}service"] == "lead", "self is a new instance of the parent's template"

    _, refused = spawn(Agent(engine, tree, "w1"), "worker", "x2")
    assert "may not spawn agents" in refused, "a template without spawns: cannot spawn"
    assert not {"x1", "x2"} & set(tree.instance_names()), "a refused spawn spawns nothing"


def test_a_parent_lists_stops_starts_and_removes_its_own_agents_and_only_those(tree, fake_hub, engine):
    lead, clone = Agent(engine, tree, "boss"), Agent(engine, tree, "lead-clone")
    spawn(lead, "worker", "w2")
    listed, _ = tool(lead, "list_agents")
    assert {"w2", "lead-clone"} <= {a["agent"] for a in listed["agents"]}
    mine, _ = tool(clone, "list_agents")
    assert "w2" not in {a["agent"] for a in mine["agents"]}

    for verb in ("stop_agent", "start_agent", "remove_agent"):
        _, refused = tool(clone, verb, agent="w2")
        assert "that you spawned" in refused, (verb, refused)
    assert engine.instance(tree.name, "w2").raw["State"]["Running"], "another parent's agent is left alone"

    assert tool(lead, "stop_agent", agent="w2")[1] is None
    assert not engine.instance(tree.name, "w2").raw["State"]["Running"]
    assert tool(lead, "start_agent", agent="w2")[1] is None
    assert engine.instance(tree.name, "w2").raw["State"]["Running"]
    assert tool(lead, "remove_agent", agent="w2")[1] is None
    assert "w2" not in tree.instance_names()
    assert eventually(lambda: {"agent.stop", "agent.start", "agent.rm"} <= {e["Type"] for e in fake_hub.feed(tree.name, "events") if e["Agent"] == "w2"})


def test_the_children_stay_when_their_parent_is_removed_and_still_work_for_its_principal(tree, fake_hub, engine):
    clone = Agent(engine, tree, "lead-clone")
    spawn(clone, "worker", "w3")
    fake_hub.must(tree.name, "remove", Agent="lead-clone")
    assert "w3" in tree.instance_names()
    assert labels(engine, tree, "w3")[f"{LABEL_PREFIX}principal"] == "user:7", "the principal holds without the parent"
    tree.ok("agent rm --force w3")


def test_the_hub_cannot_spawn_as_an_agent(tree, fake_hub):
    assert "not as" in fake_hub.verb(tree.name, "spawn", Template="worker", Name="forged", Actor="agent:boss")["error"]
    assert "forged" not in tree.instance_names()


def test_with_no_link_an_agent_is_told_it_cannot_spawn(live_project, engine, egzo):
    image = engine.session_image(egzo.binary)
    live_project.up(spec(agents={"lead": agent(harness="custom", image=image, env={"FAKE_TUI": "cat"}, spawns=["self"])}))
    live_project.spawn("lead", "lonely")
    _, refused = spawn(Agent(engine, live_project, "lonely"), "self", "other")
    assert "no link is running" in refused, refused


def test_spawns_names_templates_of_the_project_or_self(project):
    result = project.config(spec(agents={"lead": agent(harness="custom", image="x", spawns=["ghost"])}))
    assert result.returncode != 0 and "ghost" in result.stderr and "not a template of this project" in result.stderr
