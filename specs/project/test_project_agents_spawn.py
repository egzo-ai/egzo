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

from agentapi import Agent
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
        # a harness with an AHP mode, in the fake TUI's image: what is specified here is the mode, not the chat (harness/test_harness_ahp.py)
        "rich": agent(harness="opencode", image=image, env={"FAKE_TUI": "cat"}, spawns=["self", "worker"]),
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
    """An MCP tool call: the structured result, or the error's text."""
    result = caller.mcp("tools/call", {"name": name, "arguments": arguments})["result"]
    if result.get("isError"):
        return None, result["content"][0]["text"]
    return result["structuredContent"], None


def spawn(caller, template, name, task="list the open issues and tell me"):
    return tool(caller, "spawn_agent", template=template, name=name, subject="Open issues", task=task)


def outcome(hub, project, caller, says):
    """The text of egzo's message telling the caller how an operation ended, once it says `says`."""
    told = eventually(lambda: [e["Text"] for e in hub.feed(project.name, "events")
                               if e["Type"] == "message" and e["Actor"] == "egzo" and e["To"] == caller.id_address and says in e["Text"]], seconds=90)
    return told[0]


def labels(engine, project, name):
    return engine.instance(project.name, name).labels


def hub_agent(hub, project, name):
    return next(a for a in hub.must(project.name, "project")["Agents"] if a["Name"] == name)


def test_an_agent_spawns_a_template_its_own_lists_and_the_child_gets_the_task_from_it_and_answers_it(tree, fake_hub, engine):
    lead = Agent(engine, tree, "boss")
    spawned, error = spawn(lead, "worker", "w1")
    assert error is None and spawned["agent_name"] == "w1" and spawned["note"].startswith("accepted"), (spawned, error)
    outcome(fake_hub, tree, lead, "Spawned w1 (worker)")

    child_agent = Agent(engine, tree, "w1")
    actor = f"agent:{lead.id}"
    child = labels(engine, tree, "w1")
    assert (child[f"{LABEL_PREFIX}actor"], child[f"{LABEL_PREFIX}principal"]) == (actor, "user:7"), \
        "the child is the parent's, and works for whom the parent works for"
    assert labels(engine, tree, "boss")[f"{LABEL_PREFIX}principal"] == "user:7", "an agent a person started works for them"
    row = next(r for r in json.loads(tree.ok("ps --json").stdout) if r["name"] == "w1")
    assert row["actor"] == actor, "ps shows the parent's instance id"

    messages = lambda: [e for e in fake_hub.feed(tree.name, "events") if e["Type"] == "message"]
    sent = eventually(lambda: [m for m in messages() if m["To"] == child_agent.id_address and m["Kind"] == "request"])
    assert (sent[0]["Actor"], sent[0]["Subject"], sent[0]["Text"]) == (actor, "Open issues", "list the open issues and tell me")
    task = sent[0]["ID"]
    answered = eventually(lambda: [m for m in messages() if m["Kind"] == "resolution" and m["Re"] == task], seconds=90)
    assert answered[0]["To"] == lead.id_address, "the child answers its parent's instance id"

    on_hub = eventually(lambda: hub_agent(fake_hub, tree, "w1"))
    assert (on_hub["Actor"], on_hub["Principal"]) == (actor, "user:7"), "the hub sees whose it is"
    audit = eventually(lambda: [e for e in fake_hub.feed(tree.name, "events") if e["Type"] == "agent.spawn" and e["AgentID"] == child_agent.id])
    assert (audit[0]["Actor"], audit[0]["Text"]) == (actor, "worker"), "the hub hears of the spawn, to record it"


def test_agents_lists_the_templates_what_each_may_spawn_and_who_each_agent_works_for(tree, fake_hub, engine):
    lead = Agent(engine, tree, "boss")
    spawned, error = spawn(lead, "worker", "w-info")
    assert error is None and spawned["agent_name"] == "w-info", (spawned, error)
    outcome(fake_hub, tree, lead, "Spawned w-info")

    listed, error = tool(lead, "agents")
    assert error is None, error
    assert listed["you"]["template"] == "lead"
    assert listed["you"]["principal"] == "user:7"
    assert listed["you"]["started_by"]["id"] == "user:7"
    assert listed["you"]["can_spawn"] == ["lead", "worker"]
    templates = {t["name"]: t for t in listed["templates"]}
    assert set(templates) == {"lead", "worker", "rich"}
    assert templates["lead"]["can_spawn"] == ["lead", "worker"]
    assert templates["worker"]["can_spawn"] == []

    child_agent = Agent(engine, tree, "w-info")
    child = next(a for a in listed["agents"] if a["id"] == child_agent.id)
    assert child["started_by"] == {"id": f"agent:{lead.id}", "name": "boss"}
    assert child["principal"] == "user:7"
    assert child["spawned_by_you"] is True
    tree.ok("agent rm --force w-info")


def test_a_template_spawns_only_what_it_lists_and_self_is_another_of_its_own(tree, fake_hub, engine):
    lead = Agent(engine, tree, "boss")
    _, refused = spawn(lead, "nothing-like-it", "x1")
    assert "may spawn only lead, worker" in refused, refused
    spawned, error = spawn(lead, "self", "lead-clone")
    assert error is None and spawned["agent_name"] == "lead-clone", error
    outcome(fake_hub, tree, lead, "Spawned lead-clone")
    assert labels(engine, tree, "lead-clone")[f"{LABEL_PREFIX}service"] == "lead", "self is a new instance of the parent's template"

    names = lambda caller: {t["name"] for t in caller.mcp("tools/list")["result"]["tools"]}
    spawning = {"spawn_agent", "stop_agent", "start_agent", "remove_agent"}
    assert names(lead) - names(Agent(engine, tree, "w1")) == spawning, "only a template with spawns: gets the tools to spawn"
    assert "x1" not in tree.instance_names(), "a refused spawn spawns nothing"


def test_a_parent_lists_stops_starts_and_removes_its_own_agents_and_only_those(tree, fake_hub, engine):
    lead, clone = Agent(engine, tree, "boss"), Agent(engine, tree, "lead-clone")
    spawn(lead, "worker", "w2")
    outcome(fake_hub, tree, lead, "Spawned w2")
    listed, _ = tool(lead, "agents")
    assert {"w2", "lead-clone"} <= {a["name"] for a in listed["agents"] if a["spawned_by_you"]}
    mine, _ = tool(clone, "agents")
    assert not any(a["spawned_by_you"] for a in mine["agents"] if a["name"] == "w2"), "another parent's agent is not mine"

    for verb in ("stop_agent", "start_agent", "remove_agent"):
        _, refused = tool(clone, verb, agent="w2")
        assert "that you spawned" in refused, (verb, refused)
    assert engine.instance(tree.name, "w2").raw["State"]["Running"], "another parent's agent is left alone"

    assert tool(lead, "stop_agent", agent="w2")[1] is None
    outcome(fake_hub, tree, lead, "Stopped w2")
    assert not engine.instance(tree.name, "w2").raw["State"]["Running"]
    assert tool(lead, "start_agent", agent="w2")[1] is None
    outcome(fake_hub, tree, lead, "Started w2")
    assert engine.instance(tree.name, "w2").raw["State"]["Running"]
    w2_id = Agent(engine, tree, "w2").id
    assert tool(lead, "remove_agent", agent="w2")[1] is None
    outcome(fake_hub, tree, lead, "Removed w2")
    assert "w2" not in tree.instance_names()
    assert eventually(lambda: {"agent.stop", "agent.start", "agent.rm"} <= {e["Type"] for e in fake_hub.feed(tree.name, "events") if e["AgentID"] == w2_id})


def test_the_children_stay_when_their_parent_is_removed_and_still_work_for_its_principal(tree, fake_hub, engine):
    clone = Agent(engine, tree, "lead-clone")
    spawn(clone, "worker", "w3")
    outcome(fake_hub, tree, clone, "Spawned w3")
    fake_hub.must(tree.name, "remove", Agent=clone.id)
    assert "w3" in tree.instance_names()
    assert labels(engine, tree, "w3")[f"{LABEL_PREFIX}principal"] == "user:7", "the principal holds without the parent"
    tree.ok("agent rm --force w3")


def in_ahp_mode(engine, project, name):
    """Whether an instance was spawned in AHP mode: its label, which the link reads, and what its own container is told, which agree."""
    instance = engine.instance(project.name, name)
    label = instance.labels.get(f"{LABEL_PREFIX}agent.ahp") == "1"
    assert ("EGZO_AHP=1" in instance.raw["Config"]["Env"]) == label, "the label and the environment agree"
    return label


def test_the_child_of_an_agent_in_ahp_mode_is_in_ahp_mode_and_so_is_its_own_child(tree, fake_hub, engine):
    fake_hub.must(tree.name, "spawn", Template="rich", Name="rich-1", Actor="user:7", AHP=True)
    for parent, child in (("rich-1", "rich-2"), ("rich-2", "rich-3")):
        caller = Agent(engine, tree, parent)
        assert spawn(caller, "self", child)[1] is None
        outcome(fake_hub, tree, caller, f"Spawned {child}")
        assert in_ahp_mode(engine, tree, child), f"{child} has its parent's mode"
        assert hub_agent(fake_hub, tree, child).get("AHP") is True, "the hub sees it, and shows its chat"


def test_a_child_whose_harness_has_no_ahp_mode_is_spawned_without_it(tree, fake_hub, engine):
    if "rich-1" not in tree.instance_names():
        fake_hub.must(tree.name, "spawn", Template="rich", Name="rich-1", Actor="user:7", AHP=True)
    parent = Agent(engine, tree, "rich-1")
    assert spawn(parent, "worker", "plain-child")[1] is None
    outcome(fake_hub, tree, parent, "Spawned plain-child")
    assert not in_ahp_mode(engine, tree, "plain-child")
    assert not hub_agent(fake_hub, tree, "plain-child").get("AHP")


def test_the_child_of_an_agent_not_in_ahp_mode_is_not_either(tree, fake_hub, engine):
    fake_hub.must(tree.name, "spawn", Template="rich", Name="terminal-1", Actor="user:7")
    parent = Agent(engine, tree, "terminal-1")
    assert spawn(parent, "self", "terminal-2")[1] is None
    outcome(fake_hub, tree, parent, "Spawned terminal-2")
    assert not in_ahp_mode(engine, tree, "terminal-2"), "its harness has an AHP mode, its parent does not use it"
    assert not hub_agent(fake_hub, tree, "terminal-2").get("AHP")


def test_after_the_link_restarts_a_spawn_is_carried_out_and_told(tree, fake_hub, engine):
    """The link's follow of the operations, cut when its process ends, may leave its request running in the control sidecar: the
    newest follow replaces it, so nothing the agents ask goes to a link that is gone."""
    link = f"{tree.name}-link-1"
    started = engine.inspect(link)["State"]["StartedAt"]
    engine.exec(link, "kill", "-TERM", "1")
    assert eventually(lambda: engine.inspect(link)["State"]["StartedAt"] != started and engine.inspect(link)["State"]["Running"])
    tree.ok("project up")  # a link that restarted alone is locked until `up`
    lead = Agent(engine, tree, "boss")
    eventually(lambda: spawn(lead, "worker", "w4")[0])
    outcome(fake_hub, tree, lead, "Spawned w4")
    assert "w4" in tree.instance_names()
    tree.ok("agent rm --force w4")


def test_the_hub_cannot_spawn_as_an_agent(tree, fake_hub):
    assert "not as" in fake_hub.verb(tree.name, "spawn", Template="worker", Name="forged", Actor="agent:boss")["error"]
    assert "forged" not in tree.instance_names()


def test_a_child_belongs_to_its_parents_instance_id_not_a_later_agent_of_the_same_name(tree, fake_hub, engine):
    fake_hub.must(tree.name, "spawn", Template="lead", Name="owner-505", Actor="user:7")
    parent = Agent(engine, tree, "owner-505")
    parent_id = labels(engine, tree, "owner-505")[f"{LABEL_PREFIX}instance-id"]
    spawned, error = spawn(parent, "worker", "kid-505")
    assert error is None and spawned["agent_name"] == "kid-505" and spawned["note"].startswith("accepted"), (spawned, error)
    outcome(fake_hub, tree, parent, "Spawned kid-505")

    child = labels(engine, tree, "kid-505")
    child_id = child[f"{LABEL_PREFIX}instance-id"]
    assert child[f"{LABEL_PREFIX}actor"] == f"agent:{parent_id}", "the child's actor is its parent's instance id"
    assert f"{LABEL_PREFIX}parent" not in child, "the actor is the parent reference; there is no separate parent label"
    on_hub = hub_agent(fake_hub, tree, "kid-505")
    assert (on_hub["ID"], on_hub["Name"], on_hub["Actor"]) == (child_id, "kid-505", f"agent:{parent_id}"), \
        "the hub sees the child's own id and its parent's instance id"

    events = fake_hub.feed(tree.name, "events")
    sent = next(e for e in events if e["Type"] == "message" and e["To"] == f"agent:{child_id}" and e["Kind"] == "request")
    assert (sent["Actor"], sent["To"], sent["AgentID"], sent["AgentName"]) == (f"agent:{parent_id}", f"agent:{child_id}", child_id, "kid-505"), \
        "the task is stored and sent from the parent's id to the child's id"

    tree.ok("agent rm --force owner-505")
    fake_hub.must(tree.name, "spawn", Template="lead", Name="owner-505", Actor="user:7")
    later_id = labels(engine, tree, "owner-505")[f"{LABEL_PREFIX}instance-id"]
    assert later_id != parent_id, "a new instance of the name has an id of its own"
    later = Agent(engine, tree, "owner-505")
    for verb in ("stop_agent", "start_agent", "remove_agent"):
        _, refused = tool(later, verb, agent="kid-505")
        assert "that you spawned" in refused, (verb, refused)
    assert engine.instance(tree.name, "kid-505").raw["State"]["Running"], "the later agent of the name left the child alone"
    listed, error = tool(later, "agents")
    assert error is None and not any(a["name"] == "kid-505" and a["spawned_by_you"] for a in listed["agents"]), \
        "the later agent of the name does not own the child"

    assert labels(engine, tree, "kid-505")[f"{LABEL_PREFIX}actor"] == f"agent:{parent_id}"
    on_hub = hub_agent(fake_hub, tree, "kid-505")
    assert (on_hub["ID"], on_hub["Actor"]) == (child_id, f"agent:{parent_id}"), \
        "the child's parent stays the removed instance, not the later agent of its name"
    tree.ok("agent rm --force kid-505")
    tree.ok("agent rm --force owner-505")
