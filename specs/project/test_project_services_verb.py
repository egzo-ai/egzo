# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""What a hub learns of a project's services through the link (docs/hub.md, "Services"): the `services` verb lists each service of the
project's egress profiles and each provider, the kind of credential it uses and the vault secret's name, the state of each sign-in as the proxy keeps it,
and by template the services of its profile and the one its harness uses for the model. Names and states only: never a secret's value.

The hub is fixtures/fakehub, core's real hub side of the protocol. Nothing is spawned and no sign-in is made: a sign-in nobody made is
`none` (proxy/test_proxy_oauth.py covers the rest of its life)."""

import json

import pytest

from hubkit import eventually
from support import agent, custom, spec

TIMEOUT = 30
OPENAI = "sk-proj-egzo-spec-services-openai-" + "1" * 32
GITHUB = "ghp_egzoSpecServicesGithub" + "2" * 20
OWN = "own-egzo-spec-services-" + "3" * 24


@pytest.fixture(scope="module")
def linked(shared_project, engine, fake_hub):
    p = shared_project
    p.env.update({"OPENAI_API_KEY": OPENAI, "GITHUB_TOKEN": GITHUB, "OWN_KEY": OWN})
    image = engine.agent_image()
    p.up(spec(
        hub={"url": fake_hub.url, "ca": str(fake_hub.ca)},
        providers={"openai": {"type": "openai", "credential": "env/OPENAI_API_KEY"}, "chatgpt": {"type": "openai", "credential": {"method": "oauth"}},
                   "claude": {"type": "anthropic", "credential": {"method": "oauth"}}},
        egress={
            "keys": {"allow": ["example.com"], "services": {"github": "env/GITHUB_TOKEN"}},
            "signin": {},
            "own": {"services": {"own": {"hosts": ["api.own.test"], "placeholder": "OWN_KEY", "headers": ["X-Api-Key"], "credential": "env/OWN_KEY"},
                                 "docs": {"hosts": ["docs.own.test"]}}},
        },
        agents={
            "codex-key": agent(harness="codex", image=image, egress="keys", provider="openai"),
            "codex-signin": agent(harness="codex", image=image, egress="signin", provider="chatgpt"),
            "claude-signin": agent(harness="claude-code", image=image, egress="signin", provider="claude"),
            "plain": custom(image, egress="own"),
        },
    ))
    p.ok("project register", input=fake_hub.code("alice") + "\n")
    assert eventually(lambda: fake_hub.verb(p.name, "services").get("result") is not None, seconds=TIMEOUT), "the link never came"
    return p


@pytest.fixture(scope="module")
def answer(linked, fake_hub):
    return fake_hub.verb(linked.name, "services")


def by_name(answer):
    return {s["Name"]: s for s in answer["result"]["Services"]}


def test_each_service_says_its_hosts_and_the_kind_of_credential_it_uses(answer):
    services = by_name(answer)
    assert services.keys() == {"openai", "github", "chatgpt", "claude", "own", "docs"}
    assert services["openai"]["Kind"] == "placeholder" and services["openai"]["Hosts"] == ["api.openai.com"]
    assert services["openai"]["Secret"] == "env/OPENAI_API_KEY" and services["openai"]["Placeholder"] == "OPENAI_API_KEY"
    assert services["github"]["Kind"] == "placeholder" and services["github"]["Secret"] == "env/GITHUB_TOKEN" and services["github"]["Placeholder"] == "GH_TOKEN"
    assert services["own"]["Kind"] == "placeholder" and services["own"]["Placeholder"] == "OWN_KEY" and services["own"]["Secret"] == "env/OWN_KEY"
    assert services["docs"]["Kind"] == "none" and not services["docs"].get("Secret"), "a service with no credential is an allow entry"
    assert services["chatgpt"]["Kind"] == "oauth" and services["chatgpt"]["Paths"] == ["/backend-api/"]
    assert services["openai"]["Profiles"] == ["keys"] and services["claude"]["Profiles"] == ["signin"]


def test_a_sign_in_says_its_state_as_the_proxy_keeps_it(answer):
    services = by_name(answer)
    assert not answer["result"].get("SignInError"), answer["result"]
    assert services["chatgpt"]["SignIn"]["state"] == "none" and services["claude"]["SignIn"]["state"] == "none"
    assert services["openai"].get("SignIn") is None, "a vault secret has no sign-in"


def test_each_template_says_the_services_of_its_profile_and_the_one_its_harness_uses_for_the_model(answer):
    templates = answer["result"]["Templates"]
    assert templates["codex-key"] == {"Profile": "keys", "Services": ["github", "openai"], "Model": ["openai"]}
    assert templates["codex-signin"]["Model"] == ["chatgpt"], "its provider"
    assert templates["claude-signin"]["Model"] == ["claude"], "its provider"
    assert templates["plain"]["Services"] == ["docs", "own"] and not templates["plain"].get("Model"), "a custom harness names no model credential"


def test_no_secret_value_goes_to_the_hub(answer):
    said = json.dumps(answer)
    for value in (OPENAI, GITHUB, OWN):
        assert value not in said
