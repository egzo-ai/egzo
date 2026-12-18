# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""What a hub learns of the resources of a project's agents through the link (docs/hub.md, "Resources"): the `resources` verb says, for each
agent, its runtime as `engine/runtime` (the engine's default runtime when the template names none), its memory and CPU limits from the
container (the template's `resources`), and for a running agent what it uses now, from one reading of the engine's stats.

The hub is fixtures/fakehub, core's real hub side of the protocol."""

import pytest

from hubkit import eventually
from support import custom, spec

TIMEOUT = 30


@pytest.fixture(scope="module")
def linked(shared_project, engine, fake_hub):
    p = shared_project
    image = engine.agent_image()
    p.up(spec(hub={"url": fake_hub.url, "ca": str(fake_hub.ca)}, egress={"default": {"allow": ["example.com"]}},
              agents={"limited": custom(image, resources={"cpus": 1, "memory": "256m"}), "plain": custom(image)}))
    p.ok("project register", input=fake_hub.code("alice") + "\n")
    assert eventually(lambda: fake_hub.verb(p.name, "resources").get("result") is not None, seconds=TIMEOUT), "the link never came"
    return p


@pytest.fixture(scope="module")
def agents(linked, fake_hub, engine):
    from agentapi import Agent
    running_name, stopped_name = linked.spawn("limited"), linked.spawn("plain")
    running, stopped = Agent(engine, linked, running_name).id, Agent(engine, linked, stopped_name).id
    linked.ok("agent stop", stopped_name, timeout=120)
    said = {r["AgentID"]: r for r in fake_hub.must(linked.name, "resources")}
    return running, stopped, said


def runtime(engine):
    # the container's as the engine reports it: Podman's Docker API says "oci" for its default, which the link names
    # (on docker-kata the specs give every template the platform's Kata: conftest.py)
    return f"{'podman' if engine.cli == 'podman' else 'docker'}/{engine.agent_runtime()}"


def test_each_agent_says_its_runtime_and_the_limits_its_template_gives_it(agents, engine):
    running, stopped, said = agents
    assert said.keys() == {running, stopped}
    assert said[running]["Runtime"] == runtime(engine) and said[stopped]["Runtime"] == runtime(engine), "the engine's default runtime, or the platform's Kata"
    assert said[running]["Memory"] == 256 << 20 and said[running]["CPUs"] == 1
    assert not said[stopped].get("Memory") and not said[stopped].get("CPUs"), "a template without resources has no limit"


def test_a_running_agent_says_what_it_uses_and_a_stopped_one_nothing(agents, engine):
    running, stopped, said = agents
    usage = said[running].get("Usage")
    assert usage and 0 < usage["Memory"] < 256 << 20, said[running]
    if engine.cli == "docker":
        assert 0 <= usage["CPUs"] <= 1, "CPUs in use, from the reading and the one before it"
    else:
        assert "CPUs" not in usage, "Podman sends no earlier reading with stream=false"
    assert said[stopped].get("Usage") is None
