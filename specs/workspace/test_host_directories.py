# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Workspaces that are a directory of the host, by its path (`volume: ./notes`), as in Docker Compose: a value that starts with `.`, `/`
or `~` is a path, anything else an engine volume's name. The CLI makes the path absolute; `up` makes a missing directory as the user who
runs egzo, and refuses what is not a directory; agents and the host see each other's changes; and egzo never removes, chowns or labels it."""

import json
import os
import shutil

import pytest

from conftest import LABEL_PREFIX
from hubkit import eventually
from support import custom, mounts, spec


def in_agent(engine, project, name, command):
    return engine.exec(engine.instance(project.name, name).name, "sh", "-c", command)


def document(engine, volume, *listed, **more):
    return spec(workspaces={"notes": {"volume": str(volume)}}, agents={"writer": custom(engine.agent_image(), workspaces=list(listed or ["notes"]))}, **more)


def declared(volume, **workspace):
    return spec(workspaces={"notes": {"volume": volume, **workspace}}, agents={"writer": custom("example/writer", workspaces=["notes"])})


# --- the declaration ----------------------------------------------------------------------------------------


@pytest.mark.parametrize("volume, path", [
    (".", "{project}"), ("./notes", "{project}/notes"), ("../shared", "{parent}/shared"), (".hidden", "{project}/.hidden"),
    ("./a/../b/", "{project}/b"), ("/srv/data", "/srv/data"), ("~", "{home}"), ("~/notes", "{home}/notes"),
])
def test_a_path_is_resolved_against_the_project_directory_or_the_home(project, tmp_path, volume, path):
    resolved = project.resolved(declared(volume), env={"HOME": str(tmp_path)})
    root = project.root.resolve()
    assert resolved["workspaces"]["notes"] == {"volume": path.format(project=root, parent=root.parent, home=tmp_path)}
    assert mounts(resolved, "writer")["/home/agent/workspace/notes"]["mode"] == "rw"


def test_a_name_without_a_leading_dot_stays_an_engine_volume(project):
    (project.root / "notes").mkdir()
    assert project.resolved(declared("notes"))["workspaces"]["notes"] == {"volume": "notes"}


@pytest.mark.parametrize("volume, says", [("notes/today", "./notes/today"), ("./notes:ro", "notes:ro"), ("~someone/notes", "~/")])
def test_a_path_egzo_cannot_take_is_refused_with_what_to_write(project, volume, says):
    refused = project.config(declared(volume))
    assert refused.returncode != 0
    assert '"notes"' in refused.stderr and says in refused.stderr


def test_a_path_cannot_be_combined_with_git(project):
    refused = project.config(declared("./notes", git={"url": "https://github.com/acme/shop.git"}))
    assert refused.returncode != 0
    assert "cannot be combined with git" in refused.stderr


def test_an_agent_that_lists_a_path_is_told_the_declaration_to_write(project):
    refused = project.config(spec(agents={"writer": custom("example/writer", workspaces=["./docs:ro"])}))
    assert refused.returncode != 0
    assert "volume: ./docs}" in refused.stderr


@pytest.mark.parametrize("volume, warned", [(".", True), ("..", True), ("/", True), ("./notes", False), ("../other", False)])
def test_check_warns_about_a_directory_that_is_or_holds_the_project_directory(project, volume, warned):
    project.write(declared(volume))
    lines = project.sh("project check").stdout.splitlines()
    assert any(line.startswith("warn") and '"notes"' in line and "egzo.yaml" in line for line in lines) == warned, lines


@pytest.mark.parametrize("listed, warned", [("outer", True), ("outer:ro", False)])
def test_check_warns_about_a_directory_inside_one_an_agent_can_write(project, listed, warned):
    project.write(spec(workspaces={"outer": {"volume": "./data"}, "inner": {"volume": "./data/out"}},
                       agents={"writer": custom("example/writer", workspaces=[listed]), "reader": custom("example/reader", workspaces=["inner:ro"])}))
    lines = project.sh("project check").stdout.splitlines()
    assert any(line.startswith("warn") and '"inner"' in line and "symbolic link" in line for line in lines) == warned, lines


def test_a_bare_tilde_is_null_in_yaml_and_is_refused(project):
    project.write("name: demo\nworkspaces:\n  notes:\n    volume: ~\n")
    refused = project.sh("project check --resolved")
    assert refused.returncode != 0
    assert "egzo.yaml:4:5: workspaces.notes: volume has no value" in refused.stderr and "~/" in refused.stderr


# --- agents and the host share the files --------------------------------------------------------------------


@pytest.mark.smoke
def test_the_host_and_an_agent_see_each_others_files_and_up_made_the_directory(live_project, engine):
    p = live_project
    notes = p.root / "made" / "notes"
    p.up(document(engine, "./made/notes"))
    assert notes.is_dir() and notes.stat().st_uid == os.getuid(), "up makes the directory, as the user who runs it"
    (notes / "before.txt").write_text("from the host\n")
    name = p.spawn("writer")
    there = "/home/agent/workspace/notes"
    assert in_agent(engine, p, name, f"cat {there}/before.txt").stdout == "from the host\n"
    wrote = in_agent(engine, p, name, f"echo from the agent > {there}/agent.txt && echo more >> {there}/before.txt")
    assert wrote.returncode == 0, wrote.stderr
    assert (notes / "agent.txt").read_text() == "from the agent\n"
    assert (notes / "agent.txt").stat().st_uid == os.getuid(), "what an agent writes is the user's"
    assert (notes / "before.txt").read_text() == "from the host\nmore\n"
    (notes / "after.txt").write_text("while it runs\n")
    assert eventually(lambda: in_agent(engine, p, name, f"cat {there}/after.txt").stdout == "while it runs\n", seconds=10)
    assert not engine.volume_exists(p.volume("notes")), "no volume is made for it"

    p.ok("agent rm --force", name)
    p.ok("project down --force --volumes")
    assert sorted(f.name for f in notes.iterdir()) == ["after.txt", "agent.txt", "before.txt"], "agent rm and down leave the files"


def test_ro_refuses_writes_and_still_shows_what_the_host_changes(live_project, engine, tmp_path):
    p = live_project
    notes = tmp_path / "with a space"
    notes.mkdir()
    (notes / "seed.txt").write_text("seed\n")
    p.up(document(engine, notes, "notes:ro"))
    name = p.spawn("writer")
    there = "/home/agent/workspace/notes"
    assert in_agent(engine, p, name, f"cat {there}/seed.txt").stdout == "seed\n"
    assert in_agent(engine, p, name, f"echo no > {there}/nope.txt").returncode != 0
    assert in_agent(engine, p, name, f"echo no >> {there}/seed.txt").returncode != 0
    (notes / "later.txt").write_text("later\n")
    assert eventually(lambda: in_agent(engine, p, name, f"cat {there}/later.txt").stdout == "later\n", seconds=10)
    assert sorted(f.name for f in notes.iterdir()) == ["later.txt", "seed.txt"]


def test_a_directory_deleted_after_up_does_not_stop_a_spawn(live_project, engine):
    p = live_project
    p.up(document(engine, "./notes"))
    shutil.rmtree(p.root / "notes")
    name = p.spawn("writer")
    assert (p.root / "notes").is_dir(), "the engine makes it again"
    assert in_agent(engine, p, name, "ls /home/agent/workspace/notes").returncode == 0


def test_a_dry_run_says_it_would_make_the_directory_and_makes_nothing(live_project, engine):
    p = live_project
    p.write(document(engine, "./notes"))
    planned = p.run("project", "up", "--dry-run")
    assert f"create directory {p.root.resolve() / 'notes'}" in planned.stdout, planned.stdout + planned.stderr
    assert not (p.root / "notes").exists()
    p.up()
    assert p.run("project", "up", "--dry-run").returncode == 0, "a directory that is there is no change"


@pytest.mark.parametrize("args", [("--dry-run",), ()])
def test_up_refuses_a_path_that_is_not_a_directory(live_project, engine, args):
    p = live_project
    p.write(document(engine, "./notes"))
    (p.root / "notes").write_text("a file\n")
    refused = p.run("project", "up", *args)
    assert refused.returncode != 0
    assert '"notes"' in refused.stderr and "not a directory" in refused.stderr
    assert engine.resources(p.name) == [], "nothing was made before the path was checked"


def test_an_agent_is_told_the_workspace_is_a_directory_of_the_host_and_not_where(live_project, engine):
    p = live_project
    p.up(document(engine, "./secret-place"))
    name = p.spawn("writer")
    told = in_agent(engine, p, name, 'printf %s "$EGZO_WORKSPACE_INFO"').stdout
    assert json.loads(told) == [{"name": "notes", "kind": "directory", "path": "/home/agent/workspace/notes", "mode": "rw", "host": True}]
    assert "secret-place" not in in_agent(engine, p, name, "env").stdout


# --- the hub's Files page -----------------------------------------------------------------------------------


def linked(p, engine, fake_hub):
    p.up(document(engine, "./notes", hub={"url": fake_hub.url, "ca": str(fake_hub.ca)}))
    p.ok("project register", input=fake_hub.code("alice") + "\n")
    assert eventually(lambda: fake_hub.verb(p.name, "workspaces").get("result") is not None, seconds=30), "the link never came"


def read(fake_hub, p, path):
    request = f"GET {path} HTTP/1.1\r\nHost: files\r\nConnection: close\r\n\r\n"
    return fake_hub.verb(p.name, "files", Workspace="notes", Instance="", Input=request, Seconds=30)


def test_the_hub_lists_and_reads_a_host_directory_read_only(live_project, engine, fake_hub):
    p = live_project
    linked(p, engine, fake_hub)
    (p.root / "notes" / "note.txt").write_text("on the host\n")
    [listed] = fake_hub.must(p.name, "workspaces")
    assert (listed["Name"], listed["Kind"]) == ("notes", "directory")

    assert read(fake_hub, p, "/note.txt")["result"].endswith("\r\n\r\non the host\n")
    assert [e["name"] for e in json.loads(read(fake_hub, p, "/")["result"].partition("\r\n\r\n")[2])["entries"]] == ["note.txt"]
    [helper] = [c for c in engine.containers(p.name) if c.labels.get(f"{LABEL_PREFIX}kind") == "files"]
    [mount] = [m for m in helper.raw["Mounts"] if m["Destination"] == "/w"]
    assert mount["Type"] == "bind" and mount["RW"] is False


def test_the_hub_does_not_make_a_host_directory_that_is_gone(live_project, engine, fake_hub, request):
    if engine.cli == "podman":
        request.applymarker(pytest.mark.xfail(strict=True, reason="Podman's Docker API makes the missing source of any mount"))
    p = live_project
    linked(p, engine, fake_hub)
    shutil.rmtree(p.root / "notes")
    answer = read(fake_hub, p, "/")
    assert "no directory" in answer.get("error", ""), answer
    assert not (p.root / "notes").exists(), "looking at the files makes no directory"
