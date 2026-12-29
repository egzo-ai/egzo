# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Model providers and the proxy (#148): an agent holds a stand-in for the key of the provider its template names, and of no other, and the proxy
swaps it for that account's key. Two agents with one egress profile can use two accounts at one host. The provider here is one without a
type, on the specs' stand-in for httpbin.org (sitekit.py), which echoes the headers it receives."""

import json
import re

import pytest

from proxykit import Probe
from sitekit import make_certificates, serving, upstream
from support import custom, spec

PLACEHOLDER = re.compile(r"egzo-ph-[0-9a-f]{32}")
PERSONAL, WORK = "sk-spec-personal-0123456789abcdef", "sk-spec-work-0123456789abcdef"


def account(ref):
    return {"hosts": ["httpbin.org"], "env": "LLM_KEY", "headers": ["X-Egzo-Secret"], "credential": ref}


@pytest.fixture(scope="module")
def sandbox(shared_project, engine):
    shared_project.env.update({"PERSONAL_KEY": PERSONAL, "WORK_KEY": WORK})
    make_certificates(shared_project.root)
    image = engine.agent_image()
    shared_project.up(spec(
        proxy=upstream(),
        providers={"personal": account("env/PERSONAL_KEY"), "work": account("env/WORK_KEY")},
        egress={"default": {}, "reaches": {"allow": ["httpbin.org"]}},
        agents={
            "mine": custom(image, provider="personal"),
            "work": custom(image, provider="work"),
            "none": custom(image, egress="reaches"),
            "denied": custom(image),
        },
    ))
    with serving(engine, shared_project):
        yield shared_project


@pytest.fixture(scope="module")
def probe(sandbox, engine):
    return Probe(engine, sandbox)


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox):
    sandbox.retire()
    yield


def received(probe, name, value):
    """The X-Egzo-Secret that httpbin.org received from a request the instance made with value in it."""
    echoed = probe.curl(name, "-H", f"X-Egzo-Secret: {value}", "https://httpbin.org/headers")
    assert echoed.returncode == 0, echoed.stderr
    return json.loads(echoed.stdout)["headers"].get("X-Egzo-Secret")


def test_two_agents_of_one_profile_each_use_the_account_they_name(sandbox, engine, probe):
    mine, work = sandbox.spawn("mine"), sandbox.spawn("work")
    held = {name: probe.env(name)["LLM_KEY"] for name in (mine, work)}
    assert all(PLACEHOLDER.fullmatch(value) for value in held.values()) and held[mine] != held[work]
    assert received(probe, mine, held[mine]) == PERSONAL
    assert received(probe, work, held[work]) == WORK
    assert received(probe, mine, held[work]) == held[work], "another agent's stand-in is a meaningless string"
    for name in (mine, work):
        raw = json.dumps(probe.container(name).raw)
        assert PERSONAL not in raw and WORK not in raw
    log = probe.proxy_log()
    assert PERSONAL not in log and WORK not in log


def test_an_agent_that_names_no_provider_holds_none_and_reaches_none(sandbox, probe):
    name = sandbox.spawn("denied")
    assert "LLM_KEY" not in probe.env(name)
    assert probe.curl(name, "https://httpbin.org/headers").returncode != 0, "the host comes with the provider, not with the profile"
    assert "LLM_KEY" not in probe.env(sandbox.spawn("none"))


def test_the_audit_names_the_provider_whose_key_went_with_a_request(sandbox, probe):
    name = sandbox.spawn("work")
    received(probe, name, probe.env(name)["LLM_KEY"])
    requests = probe.requests_to("httpbin.org", agent=name)
    assert [e["substituted"] for e in requests] == [["work"]], requests
