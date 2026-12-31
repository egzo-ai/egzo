# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""`egzo agent recreate`: a new container for an instance that stays the same one (#644). It keeps its id, its token, its messages, its
home and its workspaces; what else the container held goes. When the new container does not come up, the old one is put back. An agent that
runs is interrupted, so it takes --force. (What else takes it needs a changed template: test_agent_stale.py.)"""

import json

import pytest

from agentapi import Agent
from support import custom, spec


@pytest.fixture(scope="module")
def sandbox(shared_project, engine):
    """The template `fragile` runs on an image of its own, which a spec replaces."""
    p = shared_project
    p.fragile = f"{p.name}-fragile:spec"
    assert engine.run("tag", engine.agent_image(), p.fragile).returncode == 0
    p.up(spec(workspaces={"notes": {}}, agents={
        "coder": custom(engine.agent_image(), workspaces=["notes"]), "fragile": custom(p.fragile, workspaces=["notes"])}))
    yield p
    engine.run("image", "rm", "-f", p.fragile)


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox):
    sandbox.retire()
    yield


def in_instance(engine, project, name, command):
    return engine.exec(project.container(name), "sh", "-c", command)


def env(instance):
    """Its variables, less the HOSTNAME Podman adds: the container's id."""
    return sorted(e for e in instance.raw["Config"]["Env"] if not e.startswith("HOSTNAME="))


def test_recreate_makes_a_new_container_for_the_same_instance_on_its_data(sandbox, engine):
    p = sandbox
    p.spawn("coder", "worker")
    before = engine.instance(p.name, "worker")
    assert in_instance(engine, p, "worker", "echo kept > /home/agent/workspace/note && echo gone > /tmp/note").returncode == 0
    p.ok("message send worker", "still to do")

    refused = p.sh("agent recreate worker")
    assert refused.returncode != 0 and "worker: running" in refused.stderr and "--force" in refused.stderr
    assert engine.instance(p.name, "worker").raw["Id"] == before.raw["Id"], "nothing is changed"
    code, _ = Agent(engine, p, "worker").call("POST", "/v1/state", {"state": "working"})
    assert code < 300
    said = p.ok("agent recreate worker --force", timeout=300).stdout
    assert "recreate worker (it was working)" in said
    after = engine.instance(p.name, "worker")
    assert after.raw["Id"] != before.raw["Id"] and after.raw["State"]["Running"]
    assert after.labels == before.labels and env(after) == env(before), "the same instance"
    assert in_instance(engine, p, "worker", "cat /home/agent/workspace/note").stdout == "kept\n"
    assert in_instance(engine, p, "worker", "test ! -e /tmp/note").returncode == 0, "the container is a new one"
    assert "still to do" in p.ok("message ls").stdout, "what was asked of it is still open"
    assert [r.name for r in engine.instances(p.name)] == [p.container("worker")], "nothing of the old one is left"
    assert p.ok("agent ls --removed --json").stdout.strip() == "[]"


def test_a_stopped_instance_stays_stopped(sandbox, engine):
    p = sandbox
    p.spawn("coder", "resting")
    assert in_instance(engine, p, "resting", "echo kept > /home/agent/workspace/note").returncode == 0
    p.ok("stop resting")
    before = engine.instance(p.name, "resting").raw["Id"]
    p.ok("agent recreate resting", timeout=300)
    after = engine.instance(p.name, "resting")
    assert after.raw["Id"] != before and not after.raw["State"]["Running"]
    p.ok("start resting", timeout=300)
    assert in_instance(engine, p, "resting", "cat /home/agent/workspace/note").stdout == "kept\n"


def test_a_paused_instance_counts_as_running(sandbox, engine):
    p = sandbox
    p.spawn("coder", "paused")
    assert engine.run("pause", p.container("paused")).returncode == 0
    refused = p.sh("agent recreate paused")
    assert refused.returncode != 0 and "paused: running" in refused.stderr
    p.ok("agent recreate paused --force", timeout=300)
    assert engine.instance(p.name, "paused").raw["State"]["Status"] == "running"


def test_a_new_container_that_does_not_come_up_leaves_the_old_one_running(sandbox, engine):
    p = sandbox
    p.spawn("fragile", "lucky")
    before = engine.instance(p.name, "lucky").raw["Id"]
    broken = f"{p.name}-broken"
    try:
        assert engine.run("create", "--name", broken, engine.agent_image()).returncode == 0
        assert engine.run("commit", "--change", 'ENTRYPOINT ["false"]', "--change", "CMD []", broken, p.fragile).returncode == 0
        failed = p.sh("agent recreate lucky --force", timeout=300)
        assert failed.returncode != 0 and "lucky" in failed.stderr
        after = engine.instance(p.name, "lucky")
        assert after.raw["Id"] == before and after.raw["State"]["Running"] and after.name == p.container("lucky")
        assert len(engine.instances(p.name)) == 1
    finally:
        engine.run("rm", "-f", broken)
        engine.run("tag", engine.agent_image(), p.fragile)
    p.ok("agent recreate lucky --force", timeout=300)
    assert engine.instance(p.name, "lucky").raw["Id"] != before


def test_a_recreate_that_was_cut_short_is_finished_by_asking_again(sandbox, engine):
    p = sandbox
    p.spawn("coder", "cut")
    p.ok("stop cut")
    assert engine.run("rename", p.container("cut"), f"{p.container('cut')}.old").returncode == 0
    assert "cut" in p.instance_names()
    p.ok("agent recreate cut", timeout=300)
    assert [r.name for r in engine.instances(p.name)] == [p.container("cut")]


def test_what_a_recreate_that_was_cut_short_left_is_never_taken_for_the_instance(sandbox, engine):
    p = sandbox

    def leave(name):
        labels = [part for key, value in engine.instance(p.name, name).labels.items() for part in ("--label", f"{key}={value}")]
        assert engine.run("create", "--name", f"{p.container(name)}.old", *labels, engine.agent_image()).returncode == 0
        return f"{p.container(name)}.old"

    def state(container):
        return engine.inspect(container)["State"]["Running"]

    p.spawn("coder", "twice")
    left = leave("twice")
    assert [row["name"] for row in json.loads(p.ok("agent ls --json").stdout)] == ["twice"]
    p.ok("stop twice")
    assert not state(p.container("twice"))
    p.ok("start twice", timeout=300)
    assert state(p.container("twice")) and not state(left)
    p.ok("agent recreate twice --force", timeout=300)
    assert [r.name for r in engine.instances(p.name)] == [p.container("twice")]
    leave("twice")
    p.ok("agent rm --force twice")
    assert engine.instances(p.name) == []


def test_only_an_instance_with_a_container_can_be_recreated(sandbox, engine):
    p = sandbox
    unknown = p.sh("agent recreate nobody")
    assert unknown.returncode != 0 and "nobody" in unknown.stderr
    p.spawn("coder", "lost")
    assert engine.run("rm", "-f", p.container("lost")).returncode == 0
    lost = p.sh("agent recreate lost")
    assert lost.returncode != 0 and "--keep-data" in lost.stderr and "--reuse" in lost.stderr
