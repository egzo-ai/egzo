# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""A template's runtime: the OCI runtime its instances run under, as the engine names it (`runtime: NAME`, or the long form
`runtime: {name: NAME, ...}`). It is set on the agent's container and on nothing else: egzo's own containers (control, the proxy,
the relay, the helpers) run under the engine's default. A change makes the existing instances stale, and `up` recreates them under it.

The specs name a runtime every engine of its kind has and that is not its default (engine.named_runtime()), so that they need no
Kata and tell an agent's runtime from the default one. On Podman, whose Docker API ignores the runtime a container asks for
(containers/podman#30082), egzo refuses a template's runtime (#353): there the specs of an agent's runtime do not apply, and one spec
checks the refusal."""

import pytest

from conftest import LABEL_PREFIX
from support import custom, spec

PROJECT_ENV = {"ANTHROPIC_API_KEY": "a"}


def document(image, runtime, **extra):
    return spec(
        local_ports={"bind": "127.0.0.1"},
        agents={"coder": custom(image, runtime=runtime, ports={"site": "8080/http"}, **extra), "plain": custom(image)},
    )


@pytest.fixture(scope="module")
def project(shared_project, engine):
    if engine.cli == "podman":
        pytest.skip("egzo refuses a template's runtime on Podman (#353)")
    shared_project.up(document(engine.agent_image(), engine.named_runtime()))
    return shared_project


@pytest.fixture(autouse=True)
def as_the_module_left_it(request, engine):
    if "project" not in request.fixturenames:
        yield
        return
    project = request.getfixturevalue("project")
    project.write(document(engine.agent_image(), engine.named_runtime()))
    project.retire()
    project.up()
    yield


def test_a_templates_runtime_reaches_its_instances_containers_and_only_theirs(project, engine):
    p = project
    named, default = engine.named_runtime(), engine.default_runtime()
    p.spawn("coder")
    p.spawn("plain")
    containers = engine.containers(p.name)
    by_role = {(c.labels.get(f"{LABEL_PREFIX}kind"), c.labels.get(f"{LABEL_PREFIX}instance") or c.labels.get(f"{LABEL_PREFIX}service")): c
               for c in containers}
    assert engine.runtime_of(engine.instance(p.name, "coder-1")) == named
    # a template without one runs under the engine's default; on docker-kata the specs give it the platform's Kata (conftest)
    assert engine.runtime_of(engine.instance(p.name, "plain-1")) == engine.agent_runtime()
    own = [c for c in containers if c.labels.get(f"{LABEL_PREFIX}kind") != "agent"]
    assert {c.labels.get(f"{LABEL_PREFIX}service") for c in own} >= {"control", "proxy"}, by_role
    assert any("relay" in c.name for c in own), "coder declares a port: it has a relay"
    for c in own:
        assert engine.runtime_of(c) == default, f"{c.name} is egzo's own and runs under the engine's default"


def test_changing_the_runtime_makes_instances_stale_and_up_recreates_them_under_it(project, engine):
    p = project
    image, named, default = engine.agent_image(), engine.named_runtime(), engine.default_runtime()
    p.spawn("coder")
    p.spawn("plain")
    before = {c.name: c.raw["Id"] for c in engine.containers(p.name)}

    p.write(document(image, {"name": default}))  # the long form, naming the engine's default
    assert sorted(name for name, row in p.ps().items() if row["STALE"] == "stale") == ["coder-1"]
    assert {c.name: c.raw["Id"] for c in engine.containers(p.name)} == before, "nothing is recreated before `up`"
    assert engine.runtime_of(engine.instance(p.name, "coder-1")) == named, "the instance keeps the runtime it was spawned with"

    p.up(None, "--force")
    assert "stale" not in {row["STALE"] for row in p.ps().values()}
    assert engine.runtime_of(engine.instance(p.name, "coder-1")) == default


def test_disk_is_checked_as_a_size_and_is_no_failure_under_another_runtime(project, engine):
    """disk: is Kata's; egzo does not guess before the start what kind a runtime is, so under another one it is accepted."""
    p = project
    p.write(document(engine.agent_image(), {"name": engine.named_runtime(), "disk": "8GB"}))
    result = p.sh("project check", env=PROJECT_ENV)
    assert not [line for line in result.stdout.splitlines() if line.startswith("fail")], result.stdout

    p.write(document(engine.agent_image(), {"name": engine.named_runtime(), "disk": "a lot"}))
    result = p.sh("project check", env=PROJECT_ENV)
    assert result.returncode == 1 and "a lot" in result.stdout, "a disk that is not a size is refused like any invalid file"


def test_a_runtime_the_engine_does_not_have_fails_the_spawn_and_leaves_nothing(project, engine):
    p = project
    p.write(document(engine.agent_image(), "egzo-spec-no-such-runtime"))
    p.up()
    before = sorted(r.name for r in engine.resources(p.name))
    failed = p.sh("agent spawn coder")
    assert failed.returncode != 0
    assert "egzo-spec-no-such-runtime" in failed.stderr and "runtime" in failed.stderr, failed.stderr
    assert engine.instances(p.name) == []
    assert sorted(r.name for r in engine.resources(p.name)) == before, "a failed spawn leaves nothing behind"
    assert p.spawn("plain") == "plain-1", "other templates spawn as before"


def test_on_podman_check_and_up_refuse_a_templates_runtime_and_up_leaves_nothing(live_project, engine):
    if engine.cli != "podman":
        pytest.skip("a spec of Podman, whose Docker API ignores the runtime a container asks for")
    p = live_project
    p.write(document(engine.agent_image(), "runc"))
    check = p.sh("project check", env=PROJECT_ENV)
    assert check.returncode == 1, check.stdout
    refused = [line for line in check.stdout.splitlines() if line.startswith("fail") and '"coder"' in line]
    assert refused and "Podman" in refused[0] and "containers/podman#30082" in refused[0] and "default runtime" in refused[0], check.stdout
    assert not any('"plain"' in line for line in check.stdout.splitlines() if line.startswith("fail")), "plain names no runtime"
    up = p.run("project", "up", timeout=300)
    assert up.returncode != 0
    assert '"coder"' in up.stderr and "runc" in up.stderr and "containers/podman#30082" in up.stderr, up.stderr
    assert engine.containers(p.name) == [], "a refused up makes nothing"
