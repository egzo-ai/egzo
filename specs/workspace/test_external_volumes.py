# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Workspaces that name an existing engine volume (`volume: NAME`): egzo never creates, labels, chowns, copies into or
removes the volume; agents read and write it (or only read it with :ro); up and spawn refuse a missing volume or one of
egzo's own; config refuses a name with a slash or a volume combined with git (a path is a directory of the host: test_host_directories.py); and down/agent rm leave the volume and its content."""

import json
import secrets
import time

import pytest

from conftest import LABEL_PREFIX
from support import custom, mounts, spec


def volume_labels(engine, name):
    raw = json.loads(engine.run("volume", "inspect", name).stdout)
    data = raw[0] if isinstance(raw, list) else raw
    return data.get("Labels") or data.get("labels") or {}


def in_agent(engine, project, name, command):
    return engine.exec(engine.instance(project.name, name).name, "sh", "-c", command)


def new_volume(engine, prefix):
    name = f"spec-ext-{prefix}-{secrets.token_hex(4)}"
    created = engine.run("volume", "create", name)
    assert created.returncode == 0, created.stderr
    return name


def seed(engine, volume, text="seed\n"):
    seeded = engine.in_volumes(
        {volume: "/w"},
        f"set -e; mkdir -p /w/folder; printf '{text}' > /w/seed.txt; printf 'nested\\n' > /w/folder/n.txt; "
        f"chown -R {engine.uid}:{engine.gid} /w; chmod -R u+rwX,go+rX /w",
    )
    assert seeded.returncode == 0, seeded.stderr


# --- the declaration ----------------------------------------------------------------------------------------


def test_the_resolved_configuration_shows_an_existing_volume_as_a_directory_workspace(project):
    resolved = project.resolved(
        spec(
            workspaces={"media": {"volume": "nas-media"}, "docs": {}},
            agents={"writer": custom("example/writer", workspaces=["media:ro"])},
        )
    )
    assert resolved["workspaces"]["media"] == {"volume": "nas-media"}
    assert "volume" not in resolved["workspaces"]["docs"], "a workspace without volume: changes nothing"
    assert mounts(resolved, "writer")["/home/agent/workspace/media"] == {
        "name": "media",
        "mount": "/home/agent/workspace/media",
        "mode": "ro",
    }


@pytest.mark.parametrize("volume", ["nas-media", "a_b.c-d", "A1", "data_2"])
def test_a_volume_workspace_with_the_engines_form_is_accepted(project, volume):
    result = project.config(
        spec(workspaces={"media": {"volume": volume}}, agents={"writer": custom("example/writer", workspaces=["media"])})
    )
    assert result.returncode == 0, result.stderr


@pytest.mark.parametrize("volume", ["dir/data", "a b", "-data"])
def test_what_is_neither_a_path_nor_a_volume_name_is_refused(project, volume):
    result = project.config(
        spec(workspaces={"media": {"volume": volume}}, agents={"writer": custom("example/writer", workspaces=["media"])})
    )
    assert result.returncode != 0
    assert "media" in result.stderr and "not an engine volume name" in result.stderr


def test_a_volume_cannot_be_combined_with_git(project):
    result = project.config(
        spec(
            workspaces={"media": {"volume": "nas-media", "git": {"url": "https://github.com/acme/shop.git"}}},
            agents={"writer": custom("example/writer", workspaces=["media"])},
        )
    )
    assert result.returncode != 0
    assert "media" in result.stderr and "git" in result.stderr


# --- a project using existing volumes -----------------------------------------------------------------------


@pytest.fixture(scope="module")
def sandbox(shared_project, engine):
    p = shared_project
    media, other, fresh = new_volume(engine, "media"), new_volume(engine, "other"), new_volume(engine, "fresh")
    seed(engine, media)
    seed(engine, other, "other\n")
    p.up(
        spec(
            workspaces={"media": {"volume": media}, "alias": {"volume": media}, "library": {"volume": other}, "empty": {"volume": fresh}},
            agents={
                "writer": custom(engine.agent_image(), workspaces=["media"]),
                "twin": custom(engine.agent_image(), workspaces=["media", "alias"]),
                "reader": custom(engine.agent_image(), workspaces=["media:ro"]),
                "observer": custom(engine.agent_image(), workspaces=["empty"]),
            },
        )
    )
    yield p, {"media": media, "other": other, "fresh": fresh}
    try:
        for _ in range(20):
            result = p.run("project", "down", "--force", "--volumes")
            if result.returncode == 0 or "another egzo command" not in result.stderr and "removal of container" not in result.stderr:
                break
            time.sleep(0.25)
        assert result.returncode == 0, result.stderr
    finally:
        for name in (media, other, fresh):
            engine.run("volume", "rm", "-f", name)


@pytest.fixture
def no_instance(sandbox):
    sandbox[0].retire()
    yield


def test_up_uses_the_existing_volume_without_creating_or_labeling_it(sandbox, engine, no_instance):
    p, volumes = sandbox
    for name in volumes.values():
        assert engine.volume_exists(name)
        labels = volume_labels(engine, name)
        assert not [key for key in labels if key.startswith(LABEL_PREFIX)], labels
    assert not engine.volume_exists(p.volume("media")), "egzo made no volume of its own for a volume: workspace"
    assert not engine.volume_exists(p.volume("library")), "nor for another"


def test_an_agent_reads_and_writes_the_existing_volume_and_it_is_visible_through_the_volume(sandbox, engine, no_instance):
    p, volumes = sandbox
    name = p.spawn("writer")
    sees = in_agent(engine, p, name, "cat /home/agent/workspace/media/seed.txt /home/agent/workspace/media/folder/n.txt")
    assert sees.returncode == 0 and sees.stdout == "seed\nnested\n"
    wrote = in_agent(engine, p, name, "echo from-agent > /home/agent/workspace/media/from-agent.txt")
    assert wrote.returncode == 0, wrote.stderr
    written = engine.in_volumes({volumes["media"]: "/w"}, "cat /w/from-agent.txt")
    assert written.stdout == "from-agent\n"
    assert not engine.volume_exists(p.volume("media")), "spawn made no volume of egzo's for it"


def test_two_workspaces_can_name_the_same_existing_volume(sandbox, engine, no_instance):
    p, _ = sandbox
    name = p.spawn("twin")
    wrote = in_agent(engine, p, name, "echo shared > /home/agent/workspace/media/shared.txt")
    assert wrote.returncode == 0, wrote.stderr
    read = in_agent(engine, p, name, "cat /home/agent/workspace/alias/shared.txt")
    assert read.returncode == 0 and read.stdout == "shared\n", "both names are the same engine volume"


def test_ro_refuses_writes_and_still_reads(sandbox, engine, no_instance):
    p, volumes = sandbox
    name = p.spawn("reader")
    read = in_agent(engine, p, name, "cat /home/agent/workspace/media/seed.txt")
    assert read.returncode == 0 and read.stdout == "seed\n"
    wrote = in_agent(engine, p, name, "echo no > /home/agent/workspace/media/nope.txt")
    assert wrote.returncode != 0, "a :ro workspace refuses writes"
    assert engine.in_volumes({volumes["media"]: "/w"}, "test -e /w/nope.txt").returncode != 0


def test_an_empty_volume_stays_empty_and_keeps_its_root_owner_and_mode_after_an_agent_mounts_it(sandbox, engine, no_instance):
    p, volumes = sandbox
    volume = volumes["fresh"]

    def root():
        result = engine.in_volumes({volume: "/w"}, "stat -c '%u:%g %a' /w && test -z \"$(ls -A /w)\"")
        assert result.returncode == 0, f"the empty volume holds files: {result.stdout}{result.stderr}"
        return result.stdout.strip()

    before = root()
    name = p.spawn("observer")
    inside = in_agent(engine, p, name, "ls -A /home/agent/workspace/empty")
    assert inside.returncode == 0 and inside.stdout.strip() == "", f"the empty volume has files: {inside.stdout!r}"
    assert root() == before, "the engine copied files into or changed the root of the empty volume"


# --- failures before anything is made -----------------------------------------------------------------------


def test_a_missing_volume_stops_a_dry_run_and_up_and_is_not_created(live_project, engine):
    p = live_project
    volume = f"spec-ext-missing-{secrets.token_hex(4)}"
    assert not engine.volume_exists(volume)
    document = spec(
        workspaces={"media": {"volume": volume}},
        agents={"writer": custom(engine.agent_image(), workspaces=["media"])},
    )
    p.write(document)
    for args in (("project", "up", "--dry-run"), ("project", "up")):
        refused = p.run(*args)
        assert refused.returncode != 0, f"{args} accepted a missing volume"
        assert "media" in refused.stderr and volume in refused.stderr and "does not exist" in refused.stderr
        assert not engine.volume_exists(volume), f"{args} let the engine create the missing volume"
    assert engine.resources(p.name) == [], "nothing was made before the volume was checked"


def test_a_missing_volume_stops_a_spawn_and_is_not_created(live_project, engine):
    p = live_project
    volume = new_volume(engine, "gone")
    try:
        p.up(spec(workspaces={"media": {"volume": volume}}, agents={"writer": custom(engine.agent_image(), workspaces=["media"])}))
        removed = engine.run("volume", "rm", volume)
        assert removed.returncode == 0, removed.stderr
        refused = p.sh("agent spawn writer late")
        assert refused.returncode != 0
        assert "media" in refused.stderr and volume in refused.stderr and "does not exist" in refused.stderr
        assert not engine.volume_exists(volume), "spawn let the engine create the missing volume"
        assert engine.instance(p.name, "late") is None
    finally:
        engine.run("volume", "rm", "-f", volume)


def test_a_volume_with_any_egzo_label_is_refused_at_up(live_project, engine):
    p = live_project
    volume = f"spec-ext-owned-{secrets.token_hex(4)}"
    created = engine.run("volume", "create", "--label", f"{LABEL_PREFIX}kind=workspace", volume)
    assert created.returncode == 0, created.stderr
    try:
        p.write(spec(workspaces={"media": {"volume": volume}}, agents={"writer": custom(engine.agent_image(), workspaces=["media"])}))
        refused = p.run("project", "up")
        assert refused.returncode != 0
        assert "media" in refused.stderr and volume in refused.stderr and "egzo's own" in refused.stderr
        assert engine.resources(p.name) == [], "nothing was made before the volume was checked"
    finally:
        engine.run("volume", "rm", "-f", volume)


# --- removal leaves it alone --------------------------------------------------------------------------------


def test_agent_rm_and_down_leave_the_existing_volume_and_its_content(live_project, engine):
    p = live_project
    volume = new_volume(engine, "keep")
    try:
        p.up(spec(workspaces={"media": {"volume": volume}}, agents={"writer": custom(engine.agent_image(), workspaces=["media"])}))
        prepared = engine.in_volumes({volume: "/w"}, f"chown {engine.uid}:{engine.gid} /w")
        assert prepared.returncode == 0, prepared.stderr
        name = p.spawn("writer")
        wrote = in_agent(engine, p, name, "echo keep > /home/agent/workspace/media/keep.txt")
        assert wrote.returncode == 0, wrote.stderr
        p.ok("agent rm --force", name)
        assert engine.volume_exists(volume)
        assert engine.in_volumes({volume: "/w"}, "cat /w/keep.txt").stdout == "keep\n"
        p.ok("project down --force --volumes")
        assert engine.volume_exists(volume), "down left the existing engine volume"
        assert engine.in_volumes({volume: "/w"}, "cat /w/keep.txt").stdout == "keep\n"
    finally:
        engine.run("volume", "rm", "-f", volume)
