# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""`egzo system check`: what egzo depends on, outside any project: the engine, its isolation, the log driver, git in the image."""

import re

from conftest import SANDBOXED_RUNTIMES


def lines_of(result):
    return [line for line in result.stdout.splitlines() if line.strip()]


def test_system_check_reports_the_engine_its_isolation_its_log_and_git_and_needs_no_project(tmp_path, engine, egzo):
    # an image to try the log driver with: Podman cannot name its default driver without running something
    result = egzo.run("system", "check", cwd=tmp_path, env={**engine.env, "EGZO_IMAGE": engine.image_for(egzo.binary)})
    assert result.returncode == 0, result.stdout + result.stderr
    lines = lines_of(result)
    assert all(re.match(r"(ok|warn|fail)\s", line) for line in lines), result.stdout
    assert any(line.startswith("ok") and "engine" in line for line in lines)
    assert "internal networks work" in result.stdout, "the engine can make the internal networks isolation needs"
    assert "the host is not on them" in result.stdout, "agents cannot reach what listens on the host"
    assert re.search(r"(ok|warn)\s+.*(rootless|rootful)", result.stdout)
    isolation = next(line for line in lines if re.search(r"(ok|warn)\s+.*(rootless|rootful)", line))
    if "rootful" in isolation:
        # a host whose default runtime already sandboxes its containers is not told to pick one
        assert ("consider rootless" in isolation) == (not engine.runtime), isolation
    # the runtime is shown so anyone can confirm what they run on, and is never a warning: runc is what most engines have
    runtime = re.search(r"^(\w+)\s+runtime: containers run under (\S+),", result.stdout, re.M)
    assert runtime and runtime.group(1) == "ok", result.stdout
    if engine.runtime:
        assert runtime.group(2) == engine.runtime, f"it names {engine.runtime} on a {engine.name} platform"
    else:
        assert runtime.group(2) not in SANDBOXED_RUNTIMES, f"{runtime.group(2)} is not this platform's default runtime"
    # the runtimes a template can name, by name, and which is the default; on Podman a template can name none (#353)
    listed = re.search(r"^ok\s+runtimes: (.+)$", result.stdout, re.M)
    if engine.cli == "podman":
        assert not listed and "refuses a template's runtime" in runtime.group(0) + result.stdout, result.stdout
    else:
        assert listed, result.stdout
        assert f"{runtime.group(2)} (the default)" in listed.group(1).split(", "), listed.group(1)
        assert engine.named_runtime() in listed.group(1).split(", "), listed.group(1)
    assert not re.search(r"^(ok|warn|fail)\s+git.*host", result.stdout, re.M), "it asks nothing of the host's git"
    assert re.search(r"^(ok|warn|fail)\s+git.*(image|prep)", result.stdout, re.M), "it says what it found about git in the image"

    # egzo reads container logs (git jobs, `egzo logs`, the agents' status), so a driver that cannot be read is a problem
    log = [line for line in lines if re.match(r"(ok|warn|fail)\s+logs?\b", line)]
    assert log and log[0].startswith("ok"), result.stdout
    assert re.search(r"json-file|local|journald|k8s-file", log[0]), f"the line must name the driver: {log[0]}"
    assert re.search(r"read", log[0]) and re.search(r"follow|stream", log[0]), log[0]


def test_system_check_names_the_log_driver_even_when_there_is_no_image_to_try_it_with_and_fails_when_no_engine_answers(tmp_path, engine, egzo):
    without_image = egzo.run("system", "check", cwd=tmp_path, env={**engine.env, "EGZO_IMAGE": "egzo-spec-no-such-image:0"})
    log = [line for line in lines_of(without_image) if re.match(r"(ok|warn|fail)\s+logs?\b", line)]
    assert log and not log[0].startswith("fail"), without_image.stdout

    no_engine = egzo.run("system", "check", cwd=tmp_path, env={"DOCKER_HOST": "unix:///nonexistent.sock"})
    assert no_engine.returncode != 0 and "fail" in no_engine.stdout and "engine" in no_engine.stdout
