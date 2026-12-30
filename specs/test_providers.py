# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Model providers in the project file (#148): `providers:` holds one entry for each account at one provider, and an agent names the one it
uses, with `provider:`. It is one for every harness: a second provider is a second template. The entry's name is the user's own; its `type` is the provider's id in OpenCode and models.dev, and egzo knows where that type's
key goes. An entry without a type says it itself, with `hosts`. An agent's policy is its egress profile and its provider: a profile is the
network, `services:` is for every credential that is not a model provider's. What the proxy does with them is in
proxy/test_proxy_providers.py, what each harness is given in harness/test_harness_providers.py."""

import pytest

from support import agent, spec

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


def own_service():
    return {"hosts": ["api.example.com"], "placeholder": "API_KEY", "headers": ["X-Key"], "credential": OTHER}


def using(provider, /, *, egress=None, **fields):
    """A project whose agent `coder` uses the provider `mine`, on OpenCode unless told otherwise."""
    sections = {"egress": egress} if egress is not None else {}
    definition = agent(**{"harness": "opencode", "provider": "mine", "model": "a-model", **fields})
    return spec(providers={"mine": provider}, agents={"coder": {k: v for k, v in definition.items() if v is not None}}, **sections)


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
        agents={"mine": agent(model="glm-5.4", harness="opencode", provider="go-personal"), "work": agent(model="glm-5.4", harness="opencode", provider="go-work")},
    ))
    assert resolved["providers"]["go-personal"]["credential"]["secret"] == KEY
    assert resolved["providers"]["go-work"]["credential"]["secret"] == OTHER
    assert resolved["agents"]["mine"]["provider"] == "go-personal" and resolved["agents"]["work"]["provider"] == "go-work"


def test_one_account_serves_agents_of_different_harnesses_and_profiles(project):
    resolved = project.resolved(spec(
        providers={"go": of("opencode-go")},
        egress={"open": {"allow": ["*"]}, "strict": {"allow": ["models.opencode.ai"]}},
        agents={"open": agent(model="glm-5.4", harness="opencode", egress="open", provider="go"), "pi": agent(model="glm-5.4", harness="pi", egress="strict", provider="go")},
    ))
    assert all(resolved["agents"][name]["provider"] == "go" for name in ("open", "pi"))
    assert all(p["services"] == {} for p in resolved["egress"].values()), "a profile stays what the file says it is"


def test_an_agent_that_names_no_provider_has_none(project):
    resolved = project.resolved(spec(providers={"go": of("opencode-go")}, agents={"coder": agent(harness="opencode")}))
    assert "provider" not in resolved["agents"]["coder"], "OpenCode's free models need none"


def test_an_unknown_type_is_refused_with_the_close_one(project):
    refused(project, spec(providers={"mine": of("opencode-goo")}), 'provider "mine"', 'unknown type "opencode-goo"', 'did you mean "opencode-go"?')


def test_an_agent_can_only_name_a_provider_of_the_file(project):
    document = spec(providers={"go-work": of("opencode-go")}, agents={"coder": agent(harness="opencode", provider="go-wrok")})
    refused(project, document, 'agent "coder"', 'unknown provider "go-wrok"', 'did you mean "go-work"?')


@pytest.mark.parametrize("harness", ["claude-code", "codex", "opencode", "pi"])
def test_an_agent_uses_one_provider_whatever_its_harness(project, harness):
    """OpenCode and pi could hold several. An instance is cheap: a second provider is a second template."""
    document = using(of("opencode-go"), harness=harness, provider=["mine", "other"])
    refused(project, document, "provider", "names one provider")


def test_a_provider_needs_a_credential(project):
    refused(project, spec(providers={"go": {"type": "opencode-go"}}), 'provider "go"', "needs a credential")


def test_a_providers_secret_is_read_from_a_declared_vault(project):
    refused(project, spec(providers={"go": of("opencode-go", "ghost/KEY")}), 'provider "go"', 'unknown vault "ghost"')


@pytest.mark.parametrize("field, value", [("hosts", ["x.example.com"]), ("env", "X_KEY"), ("headers", ["X-Key"]), ("paths", ["/v1/"])])
def test_a_type_keeps_what_it_is(project, field, value):
    refused(project, spec(providers={"go": {**of("opencode-go"), field: value}}), 'provider "go"', f"{field} comes with the type")


# --- how an account is signed in ----------------------------------------------------------------


def test_a_claude_subscription_is_a_sign_in_at_anthropic(project):
    provider = project.resolved(using(of("anthropic", SIGN_IN), harness="claude-code"))["providers"]["mine"]
    assert provider["hosts"] == ["api.anthropic.com", "mcp-proxy.anthropic.com"]
    assert provider["credential"] == {"method": "oauth", "token_url": "https://platform.claude.com/v1/oauth/token"}
    assert "env" not in provider and "headers" not in provider, "the client keeps the sign-in's stand-ins"


def test_a_claude_setup_token_is_a_secret_claude_code_sends_as_a_bearer_token(project):
    credential = {"method": "setup-token", "secret": KEY}
    provider = project.resolved(using(of("anthropic", credential), harness="claude-code"))["providers"]["mine"]
    assert provider["hosts"] == ["api.anthropic.com"]
    assert provider["env"] == "CLAUDE_CODE_OAUTH_TOKEN" and provider["headers"] == ["Authorization"]
    assert provider["credential"] == credential


def test_a_chatgpt_account_is_a_sign_in_at_openai(project):
    provider = project.resolved(using(of("openai", SIGN_IN), harness="codex"))["providers"]["mine"]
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
    refused(project, using(of(type_, credential), harness=harness), 'agent "coder"', 'provider "mine"', harness, credential["method"])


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
        document = using(of(type_), harness=harness, **fields)
        if type_ in ACCEPTED[harness]:
            assert project.resolved(document)["agents"]["coder"]["provider"] == "mine", type_
        else:
            refused(project, document, 'agent "coder"', 'provider "mine"', f'{harness} cannot use type "{type_}"')


def test_pi_reads_the_coding_plans_key_from_a_variable_of_its_own(project):
    provider = project.resolved(using(of("zai-coding-plan"), harness="pi"))["providers"]["mine"]
    assert provider["env"] == "ZHIPU_API_KEY" and provider["env_by_harness"] == {"pi": "ZAI_API_KEY"}


@pytest.mark.parametrize("harness", ["claude-code", "codex", "opencode", "pi"])
@pytest.mark.parametrize("type_", ["opencode-go", "opencode"])
def test_an_opencode_account_needs_a_model(project, harness, type_):
    """Claude Code and Codex would ask for their own default. Given a Go key and no model, OpenCode 2.6.7 and pi 1.12.0 choose one that is
    billed as pay-as-you-go."""
    refused(project, using(of(type_), harness=harness, model=None), 'agent "coder"', "needs a model", 'provider "mine"')


# --- the model: the provider's own id, the same for every harness ------------------------------


@pytest.mark.parametrize("type_, harness, resolved_model", [
    ("opencode-go", "opencode", "opencode-go/a-model"), ("opencode-go", "pi", "opencode-go/a-model"),
    ("opencode-go", "claude-code", "a-model"), ("opencode-go", "codex", "a-model"), ("opencode-go", "custom", "a-model"),
    ("anthropic", "opencode", "anthropic/a-model"), ("anthropic", "claude-code", "a-model"),
    # pi has names of its own for these
    ("zai-coding-plan", "opencode", "zai-coding-plan/a-model"), ("zai-coding-plan", "pi", "zai/a-model"),
    ("togetherai", "opencode", "togetherai/a-model"), ("togetherai", "pi", "together/a-model"),
    ("fireworks-ai", "opencode", "fireworks-ai/a-model"), ("fireworks-ai", "pi", "fireworks/a-model"),
])
def test_egzo_gives_opencode_and_pi_the_models_provider(project, type_, harness, resolved_model):
    """OpenCode and pi name a model by its provider too; the file says the provider already."""
    fields = {"image": "alpine"} if harness == "custom" else {}
    assert project.resolved(using(of(type_), harness=harness, **fields))["agents"]["coder"]["model"] == resolved_model


def test_a_models_own_slashes_are_kept(project):
    assert project.resolved(using(of("openrouter"), model="some-vendor/a-model"))["agents"]["coder"]["model"] == "openrouter/some-vendor/a-model"
    assert project.resolved(using(of("openrouter"), model="openrouter/auto"))["agents"]["coder"]["model"] == "openrouter/openrouter/auto", "its own model"


@pytest.mark.parametrize("harness", ["opencode", "claude-code"])
def test_a_model_that_names_its_provider_again_is_refused(project, harness):
    refused(project, using(of("opencode-go"), harness=harness, model="opencode-go/glm-5.4"), 'agent "coder"', 'model "opencode-go/glm-5.4"', 'write "glm-5.4"')


def test_a_model_that_has_pis_own_name_of_its_provider_is_refused(project):
    """pi calls togetherai `together`: the model as pi writes it has the provider too."""
    refused(project, using(of("togetherai"), harness="pi", model="together/a-model"), 'agent "coder"', 'model "together/a-model"', 'write "a-model"')


def test_without_a_type_the_model_is_the_harnesss_own(project):
    for document in (using(own(), model="company/a-model"), spec(agents={"coder": agent(harness="opencode", model="company/a-model")})):
        assert project.resolved(document)["agents"]["coder"]["model"] == "company/a-model"


# --- a provider beside the rest of the agent -----------------------------------------------------


def test_a_provider_and_a_service_cannot_share_a_name(project):
    """The proxy's records and `egzo proxy logout` name both alike."""
    document = using(of("opencode-go"), egress={"default": {"services": {"mine": own_service()}}})
    refused(project, document, 'provider "mine"', "a service of egress profile \"default\" has the same name")


@pytest.mark.parametrize("name", ["default+mine", "Default", "a.b"])
def test_an_egress_profiles_name_is_a_plain_one(project, name):
    """An agent's policy is named `<egress profile>+<provider>`: a profile of that name would stand in for it."""
    document = using(of("opencode-go"), egress={"default": {}, name: {"allow": ["other.example.com"]}})
    refused(project, document, f'egress profile "{name}"', "a name is")


def test_an_agents_env_cannot_set_a_variable_of_its_provider(project):
    refused(project, using(of("opencode-go"), env={"OPENCODE_API_KEY": "x"}), 'agent "coder"', "OPENCODE_API_KEY", 'provider "mine"')


@pytest.mark.parametrize("service, word", [
    ({"hosts": ["other.example.com"], "placeholder": "LLM_KEY", "headers": ["X-Key"], "credential": OTHER}, "LLM_KEY"),
    ({"hosts": ["llm.example.com"], "placeholder": "SOME_KEY", "headers": ["X-Key"], "credential": OTHER}, "llm.example.com"),
])
def test_a_provider_and_a_service_of_the_agents_profile_share_neither_a_variable_nor_a_host(project, service, word):
    shared = {"default": {"services": {"api": service}}, "other": {}}
    refused(project, using(own(), egress=shared), 'agent "coder"', 'provider "mine"', 'service "api"', word)
    elsewhere = using(own(), egress=shared)
    elsewhere["agents"]["coder"]["egress"] = "other"
    assert project.resolved(elsewhere), "another profile's services are not the agent's"


def test_a_sign_in_and_a_service_of_the_agents_profile_do_not_share_a_token_url(project):
    """The proxy answers a token URL for one sign-in: it could not tell which of the two an agent makes."""
    url = "https://platform.claude.com/v1/oauth/token"
    service = {"hosts": ["api.example.com"], "credential": {"method": "oauth", "token_url": url}}
    document = using(of("anthropic", SIGN_IN), harness="claude-code", egress={"default": {"services": {"idp": service}}})
    refused(project, document, 'agent "coder"', 'provider "mine"', 'service "idp"', url)


# --- a provider egzo does not know --------------------------------------------------------------


def test_a_provider_without_a_type_says_where_its_key_goes(project):
    provider = project.resolved(using(own(paths=["/v1/"])))["providers"]["mine"]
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


@pytest.mark.parametrize("harness", ["claude-code", "codex", "opencode", "pi", "custom"])
def test_every_harness_takes_a_provider_without_a_type(project, harness):
    """The company's own gateway. Where it is, and its models, are the harness's configuration: the agent's env: or settings:."""
    fields = {"image": "alpine"} if harness == "custom" else {}
    assert project.resolved(using(own(), harness=harness, **fields))["agents"]["coder"]["provider"] == "mine"


def test_claude_code_is_pointed_at_a_gateway_with_env(project):
    gateway = own(env="ANTHROPIC_AUTH_TOKEN")
    resolved = project.resolved(using(gateway, harness="claude-code", env={"ANTHROPIC_BASE_URL": "https://llm.example.com"}))
    assert resolved["agents"]["coder"]["env"] == {"ANTHROPIC_BASE_URL": "https://llm.example.com"}


# --- the network --------------------------------------------------------------------------------


def test_a_provider_is_reachable_without_an_allow_entry(project):
    """The warning is what `project check` says of a profile that cannot reach the harness's model."""
    for harness, type_ in (("claude-code", "anthropic"), ("codex", "openai")):
        result = project.config(using(of(type_), harness=harness))
        assert result.returncode == 0, result.stderr
        assert "cannot reach" not in result.stderr, result.stderr


# --- extends ------------------------------------------------------------------------------------


def test_a_child_template_replaces_its_parents_provider(project):
    resolved = project.resolved(spec(
        providers={"go": of("opencode-go"), "claude": of("anthropic", OTHER)},
        agents={".base": agent(harness="opencode", provider="go", model="glm-5.4"), "same": {"extends": ".base"}, "other": {"extends": ".base", "provider": "claude"}},
    ))
    assert resolved["agents"]["same"]["provider"] == "go" and resolved["agents"]["other"]["provider"] == "claude"


# --- services: is for everything else -----------------------------------------------------------


@pytest.mark.parametrize("name", ["anthropic", "anthropic-oauth", "claude", "openai", "chatgpt", "opencode"])
def test_no_model_provider_is_a_built_in_service(project, name):
    refused(project, spec(egress={"default": {"services": {name: KEY}}}), f'unknown service "{name}"', "(built-in services: github)")


def test_a_service_of_ones_own_can_have_such_a_name(project):
    service = {"hosts": ["gateway.example.com"], "placeholder": "GATEWAY_KEY", "headers": ["X-Key"], "credential": KEY}
    resolved = project.resolved(using(of("opencode-go"), egress={"default": {"services": {"openai": service}}}))
    assert resolved["egress"]["default"]["services"]["openai"]["hosts"] == ["gateway.example.com"]


ADDRESS = "https://llm.example.com"


@pytest.mark.parametrize("harness, fields, provider, warns", [
    ("claude-code", {}, {}, "ANTHROPIC_BASE_URL"),
    ("claude-code", {"env": {"ANTHROPIC_BASE_URL": ADDRESS}}, {}, None),
    ("claude-code", {"settings": {"env": {"ANTHROPIC_BASE_URL": ADDRESS}}}, {}, None),
    ("claude-code", {}, {"hosts": ["api.anthropic.com"]}, None),  # where it goes by itself
    ("codex", {}, {}, "model_provider"),
    ("codex", {"settings": {"model_provider": "llm", "model_providers": {"llm": {"base_url": ADDRESS}}}}, {}, None),
    ("codex", {"settings": {"openai_base_url": ADDRESS}}, {}, None),
    ("codex", {}, {"hosts": ["api.openai.com"]}, None),
    ("custom", {"image": "example/img:1"}, {}, None),
])
def test_check_warns_when_nothing_tells_the_harness_where_a_provider_without_a_type_is(project, harness, fields, provider, warns):
    result = project.config(using(own(**provider), harness=harness, **fields))
    assert result.returncode == 0, result.stderr
    warnings = [line for line in result.stderr.splitlines() if 'provider "mine"' in line]
    assert len(warnings) == (1 if warns else 0), result.stderr
    if warns:
        assert warnings[0].startswith("warning:") and warns in warnings[0]
