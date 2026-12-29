# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""What each harness is given for the model provider its template names (#148), in the real images. OpenCode and pi know every type and read
its key from a variable. Claude Code and Codex know their own provider: for an OpenCode subscription they are given its URL and the key, as
OpenCode's documentation has them set up by hand. No model is called, so no key is real."""

import json
import tomllib

import pytest

from support import agent, spec

KEY = "oc-egzo-spec-not-a-real-key-" + "0" * 32
MODEL = "glm-5.3"
GO = "https://opencode.ai/inference/go"


@pytest.fixture(scope="module")
def sandbox(shared_project, engine, egzo):
    p = shared_project
    p.env["A_KEY"] = KEY
    image = {name: engine.harness_image(name, egzo.binary) for name in ("claude-code", "codex", "opencode", "pi")}
    p.up(
        spec(
            providers={
                "go": {"type": "opencode-go", "credential": "env/A_KEY"},
                "zen": {"type": "opencode", "credential": "env/A_KEY"},
                "plan": {"type": "zai-coding-plan", "credential": "env/A_KEY"},
            },
            agents={
                "cc-go": agent(harness="claude-code", image=image["claude-code"], provider="go", model=MODEL),
                "cc-zen": agent(harness="claude-code", image=image["claude-code"], provider="zen", model=MODEL),
                "codex-go": agent(harness="codex", image=image["codex"], provider="go", model=MODEL),
                "oc-go": agent(harness="opencode", image=image["opencode"], provider="go", model=f"opencode-go/{MODEL}"),
                "oc-plan": agent(harness="opencode", image=image["opencode"], provider="plan"),
                "pi-go": agent(harness="pi", image=image["pi"], provider="go", model=f"opencode-go/{MODEL}"),
                "pi-plan": agent(harness="pi", image=image["pi"], provider="plan"),
            },
        ),
        timeout=1200,
    )
    return p


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox):
    sandbox.retire()
    yield


def in_instance(engine, project, name, command):
    done = engine.exec(engine.instance(project.name, name).name, "sh", "-c", command)
    assert done.returncode == 0, done.stderr
    return done.stdout


def container_env(engine, project, name):
    raw = engine.instance(project.name, name).raw["Config"]
    assert KEY not in json.dumps(raw)
    return dict(item.split("=", 1) for item in raw["Env"])


@pytest.mark.parametrize("template, url", [("cc-go", f"{GO}/anthropic"), ("cc-zen", "https://opencode.ai/inference/anthropic")])
def test_claude_code_on_opencode_gets_its_url_the_stand_in_as_a_bearer_token_and_the_model_for_every_tier(sandbox, engine, template, url):
    env = container_env(engine, sandbox, sandbox.spawn(template, timeout=900))
    assert env["ANTHROPIC_BASE_URL"] == url
    assert env["ANTHROPIC_AUTH_TOKEN"].startswith("egzo-ph-")
    assert "ANTHROPIC_API_KEY" not in env, "Claude Code would send it as well"
    for tier in ("OPUS", "SONNET", "HAIKU"):  # the small tier is what Claude Code uses for its own background calls
        assert env[f"ANTHROPIC_DEFAULT_{tier}_MODEL"] == MODEL


def test_codex_on_opencode_gets_a_model_provider_that_reads_the_stand_in(sandbox, engine):
    name = sandbox.spawn("codex-go", timeout=900)
    config = tomllib.loads(in_instance(engine, sandbox, name, "cat $HOME/.codex/config.toml"))
    assert config["model"] == MODEL and config["model_provider"] == "opencode-go"
    provider = config["model_providers"]["opencode-go"]
    assert provider["base_url"] == f"{GO}/openai/v1" and provider["wire_api"] == "responses"
    assert container_env(engine, sandbox, name)[provider["env_key"]].startswith("egzo-ph-")


KEYS = {"OPENCODE_API_KEY", "ZHIPU_API_KEY", "ZAI_API_KEY"}


@pytest.mark.parametrize("template, variable", [
    ("oc-go", "OPENCODE_API_KEY"), ("oc-plan", "ZHIPU_API_KEY"), ("pi-go", "OPENCODE_API_KEY"), ("pi-plan", "ZAI_API_KEY"),
])
def test_opencode_and_pi_get_the_key_in_the_variable_they_read(sandbox, engine, template, variable):
    env = container_env(engine, sandbox, sandbox.spawn(template, timeout=900))
    assert env[variable].startswith("egzo-ph-")
    assert KEYS & env.keys() == {variable}
