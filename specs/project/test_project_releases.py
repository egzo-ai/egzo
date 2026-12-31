# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""What a project's pieces say of the egzo that made them (docs/reference/hub-link.md, "Versions and features"): the control sidecar answers
its release and its features, and `egzo ps` and `egzo system check` say when it is older than this egzo; `up` recreates a sidecar whose
image was rebuilt under the same tag; an agent whose image was built by another egzo is pointed out.

An older control sidecar is played by the sidecar image of this run with a stand-in in front of its binary, which answers `GET /v1/about`
as an older release would, and passes everything else on."""

import hashlib
import json
import secrets
import tempfile
from pathlib import Path

from support import custom, spec

SHIM = """#!/bin/sh
if [ "$1" = control ] && [ "$2" = request ] && [ "$3" = GET ] && [ "$4" = /v1/about ]; then
{reject}
{answer}
fi
exec /egzo.real "$@"
"""

# A sidecar whose `request` command takes exactly METHOD and PATH, as one older than the length argument does.
TWO_ARGUMENTS = """  if [ $# -gt 4 ]; then
    echo 'Error: accepts 2 arg(s), received 3' >&2
    exit 1
  fi"""
# A release from before /v1/about: the operator API answers what it does not know with a 404.
NO_ABOUT = "  echo 'GET /v1/about: 404 Not Found: 404 page not found' >&2\n  exit 1"
# An older release, of this core.
OLDER = """  echo '{"Release":"0.0.1","Core":1}'\n  exit 0"""


def older_image(engine, egzo, answer, two_argument=True):
    """The sidecar image of this run, with a binary that answers /v1/about as `answer` says (and, by default, takes
    exactly the two arguments an older sidecar's `request` takes)."""
    base = engine.image_for(egzo.binary)
    script = SHIM.format(reject=TWO_ARGUMENTS if two_argument else "", answer=answer)
    tag = f"egzo-spec-older:{hashlib.sha256((base + script).encode()).hexdigest()[:12]}"
    if engine.run("image", "inspect", tag).returncode == 0:
        return tag
    with tempfile.TemporaryDirectory() as context:
        (Path(context) / "egzo").write_text(script)
        (Path(context) / "Dockerfile").write_text(f"FROM {base}\nRUN mv /egzo /egzo.real\nCOPY --chmod=755 egzo /egzo\n")
        built = engine.run("build", "-t", tag, context)
    assert built.returncode == 0, f"could not build the older sidecar image:\n{built.stderr}"
    return tag


def version(project):
    return project.ok("version").stdout.split()[-1]


def rows(project):
    return {r["service"] if r["kind"] != "agent" else r["name"]: r for r in json.loads(project.ok("ps --json").stdout)}


def project_file(engine):
    return spec(agents={"web": custom(engine.agent_image())})


def test_the_control_sidecar_says_its_release_and_its_core(live_project, engine):
    live_project.up(project_file(engine))
    reply = engine.exec(f"{live_project.name}-control-1", "/egzo", "control", "request", "GET", "/v1/about")
    assert reply.returncode == 0, reply.stderr
    about = json.loads(reply.stdout)
    assert about["Release"] == version(live_project)
    assert about["Core"] == 1 and "Features" not in about, "the version of what every client of it stands on, and no feature list"
    assert rows(live_project)["control"]["status"] == "", "a control sidecar of this egzo is nothing to say"


def test_ps_and_system_check_say_the_control_sidecar_is_of_another_release(live_project, engine, egzo):
    live_project.env["EGZO_IMAGE"] = older_image(engine, egzo, OLDER, two_argument=False)
    live_project.up(project_file(engine))
    status = rows(live_project)["control"]["status"]
    assert "egzo 0.0.1" in status and f"this egzo ({version(live_project)})" in status
    assert "egzo project up" in status
    assert "egzo 0.0.1" in live_project.ok("ps").stdout, "the table says it too"

    check = live_project.ok("system check").stdout
    lines = [line for line in check.splitlines() if live_project.name in line]
    assert lines and lines[0].startswith("warn") and "egzo 0.0.1" in lines[0] and "egzo project up" in lines[0], check
    assert str(live_project.root) in lines[0], "it says where the project is, to run up there"


def test_a_control_sidecar_that_does_not_say_what_it_supports_is_older(live_project, engine, egzo):
    live_project.env["EGZO_IMAGE"] = older_image(engine, egzo, NO_ABOUT)
    live_project.up(project_file(engine))
    status = rows(live_project)["control"]["status"]
    assert "does not say what it supports" in status and "egzo project up" in status
    check = live_project.ok("system check").stdout
    assert any(line.startswith("warn") and live_project.name in line for line in check.splitlines()), check

    live_project.env["EGZO_IMAGE"] = engine.image_for(egzo.binary)
    live_project.up()
    assert rows(live_project)["control"]["status"] == "", "up brings it to this egzo"


def test_up_recreates_a_sidecar_whose_image_was_rebuilt_under_the_same_tag(live_project, engine, egzo):
    tag = f"egzo-spec-rebuilt-{secrets.token_hex(4)}:1"
    assert engine.run("tag", engine.image_for(egzo.binary), tag).returncode == 0
    try:
        live_project.env["EGZO_IMAGE"] = tag
        live_project.up(project_file(engine))
        before = engine.inspect(f"{live_project.name}-control-1")["Id"]
        with tempfile.TemporaryDirectory() as context:
            (Path(context) / "Dockerfile").write_text(f"FROM {tag}\nLABEL ai.egzo.spec-rebuilt={secrets.token_hex(4)}\n")
            assert engine.run("build", "-t", tag, context).returncode == 0
        dry = live_project.run("project", "up", "--dry-run")
        assert f"container {live_project.name}-control-1" in dry.stdout, "a dry run says it would recreate it"
        live_project.up()
        after = engine.inspect(f"{live_project.name}-control-1")
        assert after["Id"] != before, "the sidecar runs the image its tag names now"
        assert after["Image"] == json.loads(engine.run("image", "inspect", tag).stdout)[0]["Id"]
        again = live_project.run("project", "up", "--dry-run")
        assert again.returncode == 0, f"and then there is nothing to change:\n{again.stdout}"
    finally:
        live_project.run("project", "down", "--force", "--volumes")
        engine.run("image", "rm", tag)


def test_an_agent_whose_image_another_egzo_built_is_pointed_out(live_project, engine):
    tag = "egzo-spec-agent-older:1"
    if engine.run("image", "inspect", tag).returncode != 0:
        with tempfile.TemporaryDirectory() as context:
            (Path(context) / "Dockerfile").write_text(f"FROM {engine.agent_image()}\nLABEL ai.egzo.release=0.0.1\n")
            assert engine.run("build", "-t", tag, context).returncode == 0
    live_project.up(spec(agents={"old": custom(tag), "plain": custom(engine.agent_image())}))
    live_project.spawn("old", "aged")
    live_project.spawn("plain", "bare")
    found = rows(live_project)
    assert found["aged"]["imageRelease"] == "0.0.1"
    assert not found["bare"].get("imageRelease"), "an image no egzo labelled says nothing"
    table = live_project.ok("ps").stdout
    line = [line for line in table.splitlines() if line.startswith("aged ")][0]
    assert f"image of egzo 0.0.1; this egzo is {version(live_project)}" in line
    assert "image of egzo" not in [line for line in table.splitlines() if line.startswith("bare ")][0]


def test_the_harness_images_say_the_egzo_release_that_built_them(engine, egzo):
    base = engine._build_harness_dir("base", "EGZO_IMAGE", engine.image_for(egzo.binary), egzo.binary)
    labels = json.loads(engine.run("image", "inspect", base).stdout)[0]["Config"]["Labels"] or {}
    release = egzo.run("version").stdout.split()[-1]
    assert labels.get("ai.egzo.release") == release
