# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""`egzo project check` (is the file valid, can every secret be read, and what `--resolved` prints) and `egzo system check` (what egzo
depends on, outside any project). The other command groups are in the specs of what they do: `agent/`, `message/`, `workspace/`."""

import os
import re

import pytest

from support import agent, custom, spec, uses


def test_check_of_a_valid_project_prints_ok_lines_and_exits_zero(project):
    project.write(spec(**uses("env/TOKEN")))
    result = project.sh("project check", env={"TOKEN": "a-secret"})
    assert result.returncode == 0, result.stdout + result.stderr
    lines = [line for line in result.stdout.splitlines() if line.strip()]
    assert all(re.match(r"(ok|info|warn|fail)\s", line) for line in lines), result.stdout
    assert any(line.startswith("ok") and "egzo.yaml" in line for line in lines)
    assert any(line.startswith("ok") and "env/TOKEN" in line for line in lines)


def test_check_exits_one_on_an_invalid_file_and_says_why(project):
    project.write(spec(agents={"coder": agent(workspaces=["nope"])}))
    result = project.sh("project check")
    assert result.returncode == 1
    assert "nope" in result.stdout + result.stderr


@pytest.mark.parametrize("value, word", [(None, "missing"), ("", "missing")])
def test_check_exits_one_when_an_environment_secret_is_missing_or_empty(project, value, word):
    project.write(spec(**uses("env/TOKEN")))
    result = project.sh("project check", env={} if value is None else {"TOKEN": value})
    assert result.returncode == 1, result.stdout
    line = next(line for line in result.stdout.splitlines() if "env/TOKEN" in line)
    assert line.startswith("fail") and word in line


def test_check_never_prints_a_secret_value(project):
    project.write(spec(**uses("env/TOKEN")))
    result = project.sh("project check", env={"TOKEN": "hunter2-the-value"})
    assert "hunter2-the-value" not in result.stdout + result.stderr


def test_check_with_a_pass_entry_that_does_not_exist_exits_one(project):
    project.write(spec(**uses("main/no/such/entry", backend="pass")))
    assert project.sh("project check").returncode == 1


def test_check_resolved_prints_the_configuration_and_does_not_read_secrets(project):
    project.write(spec(**uses("env/TOKEN"), workspaces={"foo": {}}))
    result = project.sh("project check --resolved", env={})
    assert result.returncode == 0, result.stderr
    assert "path" not in result.yaml()["workspaces"]["foo"]


# --- git remotes -------------------------------------------------------------------------------------------
# The base clone and the fetch before each worktree go through the proxy, as the egress profile of a template that lists the
# workspace, so a remote host the profile does not reach fails them; the check says so before `up` does, and warns only.

REPO = {"git": {"url": "https://github.com/acme/shop.git"}}


def remote_warnings(result):
    return [line for line in result.stdout.splitlines() if line.startswith("warn") and "git remote" in line]


def test_check_warns_when_an_agent_cannot_reach_the_git_remote_of_its_workspace(project):
    project.write(spec(
        egress={"default": {"allow": ["models.example.com"]}},
        workspaces={"shop": REPO},
        agents={"coder": custom("example/coder", workspaces=["shop"])},
    ))
    result = project.sh("project check")
    assert result.returncode == 0, result.stdout + result.stderr
    [line] = remote_warnings(result)
    assert "coder" in line and "shop" in line and "default" in line, line
    assert "cannot reach github.com," in line, line


@pytest.mark.parametrize("profile, env", [
    ({"allow": ["github.com"]}, {}),
    ({"allow": ["*.example.com", "*"]}, {}),
    ({"services": {"github": "env/GH_TOKEN"}}, {"GH_TOKEN": "a-token"}),
], ids=["allow", "wildcard", "service"])
def test_check_is_quiet_about_a_git_remote_the_profile_reaches(project, profile, env):
    project.write(spec(
        egress={"default": profile},
        workspaces={"shop": REPO},
        agents={"coder": custom("example/coder", workspaces=["shop"])},
    ))
    result = project.sh("project check", env=env)
    assert result.returncode == 0, result.stdout + result.stderr
    assert remote_warnings(result) == [], result.stdout


def test_check_names_each_template_that_cannot_reach_the_remote_and_only_those(project):
    project.write(spec(
        egress={"default": {"allow": ["github.com"]}, "closed": {"allow": ["models.example.com"]}},
        workspaces={"shop": REPO, "notes": {}},
        agents={
            "coder": custom("example/coder", workspaces=["shop"]),
            "reviewer": custom("example/reviewer", egress="closed", workspaces=["shop"]),
            "writer": custom("example/writer", egress="closed", workspaces=["notes"]),
        },
    ))
    result = project.sh("project check")
    assert result.returncode == 0, result.stdout + result.stderr
    [line] = remote_warnings(result)
    assert "reviewer" in line and "closed" in line, line


def test_check_warns_about_a_git_remote_on_a_port_the_proxy_does_not_serve(project):
    project.write(spec(
        egress={"default": {"allow": ["git.example.com"]}},
        workspaces={"shop": {"git": {"url": "https://git.example.com:8443/acme/shop.git"}}},
        agents={"coder": custom("example/coder", workspaces=["shop"])},
    ))
    result = project.sh("project check")
    assert result.returncode == 0, result.stdout + result.stderr
    assert any(line.startswith("warn") and "8443" in line and "shop" in line for line in result.stdout.splitlines()), result.stdout


def test_check_refuses_an_ssh_git_remote_and_says_https(project):
    project.write(spec(
        egress={"default": {"allow": ["github.com"]}},
        workspaces={"shop": {"git": {"url": "git@github.com:acme/shop.git"}}},
        agents={"coder": custom("example/coder", workspaces=["shop"])},
    ))
    result = project.sh("project check")
    assert result.returncode == 1
    assert "https" in result.stdout + result.stderr


# --- Kata's shared memory ----------------------------------------------------------------------------------
# Kata's QEMU keeps all of a VM's memory in a file on the host's /dev/shm; a /dev/shm too small for the VMs freezes or kills one with no
# OOM message (docs/kata.md, "Host memory"). The check probes each runtime a template names (a short container under it reads its own
# mounts) and, under one whose VMs share their files over virtio-fs, reads /dev/shm on the engine's host. These specs need a platform
# with a Kata runtime (docker-kata); elsewhere they are strict xfails. The spec of a runtime that is not Kata runs everywhere.


@pytest.fixture
def kata(request, engine):
    """The Kata runtime the platform names; on a platform without one, the spec is a strict xfail."""
    if not engine.kata:
        request.applymarker(pytest.mark.xfail(strict=True, reason="this platform has no Kata runtime (docker-kata)"))
    return engine.kata_runtime()


def shm_lines(output):
    return [line for line in output.splitlines() if "/dev/shm" in line]


def test_check_says_how_much_the_hosts_shared_memory_holds_for_kata_agents(project, kata):
    project.write(spec(agents={"coder": agent(runtime=kata, resources={"memory": "64m"})}))
    result = project.sh("project check")
    assert result.returncode == 0, result.stdout + result.stderr
    lines = shm_lines(result.stdout)
    assert len(lines) == 1 and lines[0].startswith("ok") and "coder" in lines[0], result.stdout


def test_check_warns_when_the_hosts_shared_memory_cannot_hold_a_vm_of_each_kata_template(project, kata):
    """A template whose memory is larger than /dev/shm on the host cannot get it: the check warns, and does not fail (a warning cannot
    block anyone)."""
    shm = os.statvfs("/dev/shm")
    too_much = f"{2 * shm.f_frsize * shm.f_blocks // 2**20}m"
    project.write(spec(agents={"coder": agent(runtime=kata, resources={"memory": too_much})}))
    result = project.sh("project check")
    assert result.returncode == 0, result.stdout + result.stderr
    lines = shm_lines(result.stdout)
    assert len(lines) == 1 and lines[0].startswith("warn") and "coder" in lines[0], result.stdout


def test_check_says_nothing_of_shared_memory_for_a_runtime_that_is_not_kata(project, engine):
    project.write(spec(agents={"coder": agent(runtime=engine.named_runtime())}))
    assert not shm_lines(project.sh("project check").stdout)


# --- system check ------------------------------------------------------------------------------------------


def test_system_check_needs_no_project_file(tmp_path, engine, egzo):
    result = egzo.run("system", "check", cwd=tmp_path, env=engine.env)
    assert result.returncode == 0, result.stdout + result.stderr
    assert any(line.startswith("ok") and "engine" in line for line in result.stdout.splitlines())


def test_system_check_says_what_it_found_about_git_in_the_image_and_asks_nothing_of_the_host(tmp_path, engine, egzo):
    out = egzo.run("system", "check", cwd=tmp_path, env=engine.env).stdout
    assert not re.search(r"^(ok|warn|fail)\s+git.*host", out, re.M), out
    assert re.search(r"^(ok|warn|fail)\s+git.*(image|prep)", out, re.M), out


def test_system_check_does_not_check_the_project(project, engine):
    project.write(spec(agents={"coder": agent(workspaces=["nope"])}))
    result = project.sh("system check", env=engine.env)
    assert result.returncode == 0 and "egzo.yaml" not in result.stdout


