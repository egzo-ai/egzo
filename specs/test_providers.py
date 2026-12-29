# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Model providers in the project file (#148): `providers:` holds one entry for each account at one provider, and an agent lists the ones
it uses. The entry's name is the user's own; its `type` is the provider's id in OpenCode and models.dev, and egzo knows where that type's
key goes. An entry without a type says it itself, with `hosts`. An agent's policy is its egress profile and its providers: a profile is the
network, `services:` is for every credential that is not a model provider's. What the proxy does with them is in
proxy/test_proxy_providers.py, what each harness is given in harness/test_harness_providers.py."""

import pytest

from support import agent, custom, spec

KEY = "env/A_KEY"
OTHER = "env/OTHER_KEY"
SIGN_IN = {"method": "oauth"}
CONSOLE = ["/console/api/v2/config", "/console/api/websearch"]
ALL_THREE = ["Authorization", "x-api-key", "x-goog-api-key"]

# type: hosts, paths, variable, headers. Recorded from OpenCode 2.6.7 and pi 1.12.0.
TYPES = {
    "anthropic": (["api.anthropic.com"], None, "ANTHROPIC_API_KEY", ["x-api-key"]),
    "openai": (["api.openai.com"], None, "OPENAI_API_KEY", ["Authorization"]),
    "opencode-go": (["opencode.ai"], ["/inference/go/", "/zen/go/", *CONSOLE], "OPENCODE_API_KEY", ALL_THREE),
    "opencode": (["opencode.ai"], ["/inference/", "/zen/", *CONSOLE], "OPENCODE_API_KEY", ALL_THREE),
    "openrouter": (["openrouter.ai"], None, "OPENROUTER_API_KEY", ["Authorization", "x-api-key"]),
    "google": (["generativelanguage.googleapis.com"], None, "GEMINI_API_KEY", ["x-goog-api-key"]),
    "xai": (["api.x.ai"], None, "XAI_API_KEY", ["Authorization"]),
    "groq": (["api.groq.com"], None, "GROQ_API_KEY", ["Authorization"]),
    "mistral": (["api.mistral.ai"], None, "MISTRAL_API_KEY", ["Authorization"]),
    "deepseek": (["api.deepseek.com"], None, "DEEPSEEK_API_KEY", ["Authorization"]),
    "cerebras": (["api.cerebras.ai"], None, "CEREBRAS_API_KEY", ["Authorization"]),
    "togetherai": (["api.together.ai"], None, "TOGETHER_API_KEY", ["Authorization"]),
    "moonshotai": (["api.moonshot.ai"], None, "MOONSHOT_API_KEY", ["Authorization"]),
    "fireworks-ai": (["api.fireworks.ai"], None, "FIREWORKS_API_KEY", ["Authorization", "x-api-key"]),
    "zai-coding-plan": (["api.z.ai"], ["/api/coding/paas/"], "ZHIPU_API_KEY", ["Authorization"]),
    "zai": (["api.z.ai"], ["/api/paas/"], "ZHIPU_API_KEY", ["Authorization"]),
}


def of(type_, credential=KEY):
    return {"type": type_, "credential": credential}


def own(**fields):
    return {"hosts": ["llm.example.com"], "env": "LLM_KEY", "headers": ["Authorization"], "credential": KEY, **fields}


def using(providers, /, *, egress=None, **fields):
    """A project whose agent `coder` lists every provider of `providers`, on OpenCode unless told otherwise."""
    sections = {"egress": egress} if egress is not None else {}
    return spec(providers=providers, agents={"coder": agent(**{"harness": "opencode", "providers": list(providers), **fields})}, **sections)


def refused(project, document, *words):
    result = project.config(document)
    assert result.returncode != 0, result.stdout
    for word in words:
        assert word in result.stderr, result.stderr
    return result.stderr


# --- an entry: one account at one provider ------------------------------------------------------


@pytest.mark.parametrize("type_", TYPES)
def test_a_type_says_where_its_key_goes(project, type_):
    hosts, paths, variable, headers = TYPES[type_]
    provider = project.resolved(spec(providers={"mine": of(type_)}))["providers"]["mine"]
    assert provider["type"] == type_
    assert provider["hosts"] == hosts and provider.get("paths") == paths
    assert provider["env"] == variable and provider["headers"] == headers
    assert provider["credential"] == {"method": "secret", "secret": KEY}


def test_two_accounts_at_one_provider_are_two_entries_for_different_agents(project):
    resolved = project.resolved(spec(
        providers={"go-personal": of("opencode-go", KEY), "go-work": of("opencode-go", OTHER)},
        agents={"mine": agent(harness="opencode", providers=["go-personal"]), "work": agent(harness="pi", providers=["go-work"])},
    ))
    assert resolved["providers"]["go-personal"]["credential"]["secret"] == KEY
    assert resolved["providers"]["go-work"]["credential"]["secret"] == OTHER
    assert resolved["agents"]["mine"]["providers"] == ["go-personal"] and resolved["agents"]["work"]["providers"] == ["go-work"]


def test_one_account_serves_agents_of_different_harnesses_and_profiles(project):
    resolved = project.resolved(spec(
        providers={"go": of("opencode-go")},
        egress={"open": {"allow": ["*"]}, "strict": {"allow": ["models.opencode.ai"]}},
        agents={"open": agent(harness="opencode", egress="open", providers=["go"]), "pi": agent(harness="pi", egress="strict", providers=["go"])},
    ))
    assert all(resolved["agents"][name]["providers"] == ["go"] for name in ("open", "pi"))
    assert all(p["services"] == {} for p in resolved["egress"].values()), "a profile stays what the file says it is"


def test_an_agent_that_lists_no_provider_has_none(project):
    resolved = project.resolved(spec(providers={"go": of("opencode-go")}, agents={"coder": agent(harness="opencode")}))
    assert not resolved["agents"]["coder"].get("providers"), "OpenCode's free models need none"


def test_an_unknown_type_is_refused_with_the_close_one(project):
    refused(project, spec(providers={"mine": of("opencode-goo")}), 'provider "mine"', 'unknown type "opencode-goo"', 'did you mean "opencode-go"?')


def test_an_agent_can_only_list_a_provider_of_the_file(project):
    document = using({"go-work": of("opencode-go")}, providers=["go-wrok"])
    refused(project, document, 'agent "coder"', 'unknown provider "go-wrok"', 'did you mean "go-work"?')


def test_a_provider_needs_a_credential(project):
    refused(project, spec(providers={"go": {"type": "opencode-go"}}), 'provider "go"', "needs a credential")


def test_a_providers_secret_is_read_from_a_declared_vault(project):
    refused(project, spec(providers={"go": of("opencode-go", "ghost/KEY")}), 'provider "go"', 'unknown vault "ghost"')


@pytest.mark.parametrize("field, value", [("hosts", ["x.example.com"]), ("env", "X_KEY"), ("headers", ["X-Key"]), ("paths", ["/v1/"])])
def test_a_type_keeps_what_it_is(project, field, value):
    refused(project, spec(providers={"go": {**of("opencode-go"), field: value}}), 'provider "go"', f"{field} comes with the type")


# --- how an account is signed in ----------------------------------------------------------------


def test_a_claude_subscription_is_a_sign_in_at_anthropic(project):
    provider = project.resolved(using({"max": of("anthropic", SIGN_IN)}, harness="claude-code"))["providers"]["max"]
    assert provider["hosts"] == ["api.anthropic.com", "mcp-proxy.anthropic.com"]
    assert provider["credential"] == {"method": "oauth", "token_url": "https://platform.claude.com/v1/oauth/token"}
    assert "env" not in provider and "headers" not in provider, "the client keeps the sign-in's stand-ins"


def test_a_claude_setup_token_is_a_secret_claude_code_sends_as_a_bearer_token(project):
    credential = {"method": "setup-token", "secret": KEY}
    provider = project.resolved(using({"max": of("anthropic", credential)}, harness="claude-code"))["providers"]["max"]
    assert provider["hosts"] == ["api.anthropic.com"]
    assert provider["env"] == "CLAUDE_CODE_OAUTH_TOKEN" and provider["headers"] == ["Authorization"]
    assert provider["credential"] == credential


def test_a_chatgpt_account_is_a_sign_in_at_openai(project):
    provider = project.resolved(using({"plus": of("openai", SIGN_IN)}, harness="codex"))["providers"]["plus"]
    assert provider["hosts"] == ["chatgpt.com"] and provider["paths"] == ["/backend-api/"]
    assert provider["credential"] == {"method": "oauth", "token_url": "https://auth.openai.com/oauth/token",
                                      "revoke_url": "https://auth.openai.com/oauth/revoke"}


@pytest.mark.parametrize("type_, credential", [
    ("opencode-go", SIGN_IN), ("openrouter", SIGN_IN), ("openai", {"method": "setup-token", "secret": KEY}),
])
def test_a_type_takes_only_the_methods_it_has(project, type_, credential):
    refused(project, spec(providers={"mine": of(type_, credential)}), 'provider "mine"', f'type "{type_}" has no method "{credential["method"]}"')


@pytest.mark.parametrize("type_, credential, harness", [
    ("anthropic", SIGN_IN, "opencode"), ("anthropic", SIGN_IN, "pi"), ("openai", SIGN_IN, "opencode"), ("openai", SIGN_IN, "pi"),
    ("anthropic", {"method": "setup-token", "secret": KEY}, "opencode"),
])
def test_a_sign_in_is_for_the_harness_that_makes_it(project, type_, credential, harness):
    refused(project, using({"mine": of(type_, credential)}, harness=harness), 'agent "coder"', 'provider "mine"', harness, credential["method"])


# --- which harness takes which type -------------------------------------------------------------


ACCEPTED = {
    "opencode": set(TYPES),
    "pi": set(TYPES) - {"zai"},  # pi's own `zai` is the coding plan
    "claude-code": {"anthropic", "opencode-go", "opencode"},
    "codex": {"openai", "opencode-go", "opencode"},
    "custom": set(TYPES),
}


@pytest.mark.parametrize("harness", ACCEPTED)
def test_a_harness_takes_the_types_egzo_can_connect_it_to(project, harness):
    fields = {"image": "alpine"} if harness == "custom" else {}
    for type_ in TYPES:
        document = using({"mine": of(type_)}, harness=harness, model="a-model", **fields)
        if type_ in ACCEPTED[harness]:
            assert project.resolved(document)["agents"]["coder"]["providers"] == ["mine"], type_
        else:
            refused(project, document, 'agent "coder"', 'provider "mine"', f'{harness} cannot use type "{type_}"')


def test_pi_reads_the_coding_plans_key_from_a_variable_of_its_own(project):
    provider = project.resolved(using({"plan": of("zai-coding-plan")}, harness="pi"))["providers"]["plan"]
    assert provider["env"] == "ZHIPU_API_KEY" and provider["env_by_harness"] == {"pi": "ZAI_API_KEY"}


@pytest.mark.parametrize("harness, native", [("claude-code", "anthropic"), ("codex", "openai")])
def test_claude_code_and_codex_use_one_provider(project, harness, native):
    document = using({"native": of(native), "go": of("opencode-go", OTHER)}, harness=harness, model="a-model")
    refused(project, document, 'agent "coder"', f"{harness} uses one provider", '"native"', '"go"')


@pytest.mark.parametrize("harness", ["claude-code", "codex"])
@pytest.mark.parametrize("type_", ["opencode-go", "opencode"])
def test_claude_code_and_codex_need_a_model_on_opencode(project, harness, type_):
    """Their default models are their own provider's: nothing says OpenCode serves them."""
    refused(project, using({"mine": of(type_)}, harness=harness), 'agent "coder"', "needs a model", 'provider "mine"')


# --- one agent's providers together -------------------------------------------------------------


def test_an_agent_can_use_providers_of_several_types(project):
    providers = {"go": of("opencode-go"), "claude": of("anthropic", OTHER), "router": of("openrouter", OTHER)}
    assert project.resolved(using(providers))["agents"]["coder"]["providers"] == ["go", "claude", "router"]


@pytest.mark.parametrize("first, second", [
    (of("opencode-go", KEY), of("opencode-go", OTHER)),
    (of("anthropic", KEY), of("anthropic", SIGN_IN)),
])
def test_an_agent_uses_one_account_of_a_type(project, first, second):
    document = using({"a": first, "b": second}, harness="custom", image="alpine")
    refused(project, document, 'agent "coder"', '"a"', '"b"', f'one account of type "{first["type"]}"')


def test_an_agent_uses_go_and_pay_as_you_go_with_one_key(project):
    """Both read OPENCODE_API_KEY, and a workspace's key serves both: the URL says which is billed."""
    assert project.resolved(using({"go": of("opencode-go"), "zen": of("opencode")}))["agents"]["coder"]["providers"] == ["go", "zen"]
    refused(project, using({"go": of("opencode-go"), "zen": of("opencode", OTHER)}), 'agent "coder"', '"go"', '"zen"', "OPENCODE_API_KEY")


def test_a_provider_listed_twice_is_refused(project):
    refused(project, using({"go": of("opencode-go")}, providers=["go", "go"]), 'agent "coder"', 'provider "go" is listed twice')


def test_an_agents_env_cannot_set_a_variable_of_its_provider(project):
    refused(project, using({"go": of("opencode-go")}, env={"OPENCODE_API_KEY": "x"}), 'agent "coder"', "OPENCODE_API_KEY", 'provider "go"')


@pytest.mark.parametrize("service, word", [
    ({"hosts": ["other.example.com"], "placeholder": "LLM_KEY", "headers": ["X-Key"], "credential": OTHER}, "LLM_KEY"),
    ({"hosts": ["llm.example.com"], "placeholder": "SOME_KEY", "headers": ["X-Key"], "credential": OTHER}, "llm.example.com"),
])
def test_a_provider_and_a_service_of_the_agents_profile_share_neither_a_variable_nor_a_host(project, service, word):
    providers = {"llm": own()}
    shared = {"default": {"services": {"api": service}}, "other": {}}
    refused(project, using(providers, egress=shared), 'agent "coder"', 'provider "llm"', 'service "api"', word)
    elsewhere = spec(providers=providers, egress=shared, agents={"coder": agent(harness="opencode", egress="other", providers=["llm"])})
    assert project.resolved(elsewhere), "another profile's services are not the agent's"


# --- a provider egzo does not know --------------------------------------------------------------


def test_a_provider_without_a_type_says_where_its_key_goes(project):
    provider = project.resolved(using({"llm": own(paths=["/v1/"])}))["providers"]["llm"]
    assert "type" not in provider
    assert provider["hosts"] == ["llm.example.com"] and provider["paths"] == ["/v1/"]
    assert provider["env"] == "LLM_KEY" and provider["headers"] == ["Authorization"]
    assert provider["credential"] == {"method": "secret", "secret": KEY}


@pytest.mark.parametrize("missing, words", [("env", "needs env"), ("headers", "needs headers"), ("credential", "needs a credential")])
def test_a_provider_without_a_type_needs_all_of_it(project, missing, words):
    provider = own()
    del provider[missing]
    refused(project, spec(providers={"llm": provider}), 'provider "llm"', words)


def test_a_provider_needs_a_type_or_hosts(project):
    refused(project, spec(providers={"llm": {"credential": KEY}}), 'provider "llm"', "needs a type or hosts")


def test_a_providers_key_goes_to_exact_hosts(project):
    refused(project, spec(providers={"llm": own(hosts=["*.example.com"])}), 'provider "llm"', '"*.example.com" is a wildcard')


def test_claude_code_and_codex_take_no_provider_without_a_type(project):
    for harness in ("claude-code", "codex"):
        refused(project, using({"llm": own()}, harness=harness, model="a-model"), 'agent "coder"', f'{harness} cannot use provider "llm"', "no type")


# --- the network --------------------------------------------------------------------------------


def test_a_provider_is_reachable_without_an_allow_entry(project):
    """The warning is what `project check` says of a profile that cannot reach the harness's model."""
    for harness, type_ in (("claude-code", "anthropic"), ("codex", "openai")):
        result = project.config(using({"mine": of(type_)}, harness=harness))
        assert result.returncode == 0, result.stderr
        assert "cannot reach" not in result.stderr, result.stderr


# --- extends, jobs ------------------------------------------------------------------------------


def test_an_agent_inherits_its_parents_providers(project):
    resolved = project.resolved(spec(
        providers={"go": of("opencode-go"), "claude": of("anthropic", OTHER)},
        agents={".base": agent(harness="opencode", providers=["go"]), "coder": {"extends": ".base", "providers": ["claude"]}},
    ))
    assert resolved["agents"]["coder"]["providers"] == ["go", "claude"]


def job(**fields):
    return spec(providers={"go": of("opencode-go")}, agents={"coder": custom("alpine", jobs=["eval"])},
                jobs={"eval": {"image": "alpine:3", **fields}})


def test_a_job_template_names_the_providers_a_request_may_use(project):
    assert project.resolved(job(providers={"go": "the team's Go subscription"}))["jobs"]["eval"]["providers"] == {"go": "the team's Go subscription"}
    refused(project, job(providers={"nope": "x"}), 'job "eval"', 'unknown provider "nope"')
    refused(project, job(providers={"go": ""}), 'job "eval"', 'provider "go" needs a description')


# --- model providers left services: -------------------------------------------------------------


MOVED = {
    "anthropic": (KEY, "{ type: anthropic, credential: env/A_KEY }"),
    "anthropic-oauth": (KEY, "{ type: anthropic, credential: { method: setup-token, secret: env/A_KEY } }"),
    "claude": ({"credential": SIGN_IN}, "{ type: anthropic, credential: { method: oauth } }"),
    "openai": (KEY, "{ type: openai, credential: env/A_KEY }"),
    "chatgpt": ({"credential": SIGN_IN}, "{ type: openai, credential: { method: oauth } }"),
    "opencode": (KEY, "{ type: opencode-go, credential: env/A_KEY }"),
}


@pytest.mark.parametrize("name", MOVED)
def test_a_model_provider_in_services_is_refused_with_what_to_write_instead(project, name):
    binding, replacement = MOVED[name]
    error = refused(project, spec(egress={"default": {"services": {name: binding}}}), f'service "{name}"', "providers:", replacement)
    if name == "opencode":
        assert "{ type: opencode, credential: env/A_KEY }" in error, "it cannot tell a Go subscription from pay-as-you-go: it names both"


def test_a_service_cannot_extend_a_model_provider_either(project):
    service = {"extends": "anthropic", "credential": KEY}
    refused(project, spec(egress={"default": {"services": {"work": service}}}), 'service "work"', "providers:", "work: { type: anthropic, credential: env/A_KEY }")


def test_a_service_of_ones_own_can_still_have_such_a_name(project):
    service = {"hosts": ["gateway.example.com"], "placeholder": "GATEWAY_KEY", "headers": ["X-Key"], "credential": KEY}
    resolved = project.resolved(spec(providers={"go": of("opencode-go")}, egress={"default": {"services": {"openai": service}}}))
    assert resolved["egress"]["default"]["services"]["openai"]["hosts"] == ["gateway.example.com"]


def test_github_is_the_built_in_service_that_stays(project):
    error = refused(project, spec(egress={"default": {"services": {"kubernetes": KEY}}}), 'unknown service "kubernetes"')
    assert "(built-in services: github)" in error, error
