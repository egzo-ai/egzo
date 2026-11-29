# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""A service's credential: how the proxy gets what it puts into requests. `method: secret` reads a secret from a vault at `up`
(a string is short for it); `method: oauth` captures the tokens of a sign-in and renews them in the proxy. What the file says; what the
proxy does with an OAuth sign-in is in `proxy/test_proxy_oauth.py`."""

import pytest

from support import profile, spec

DEPLOY = {"hosts": ["api.deploy.example.com"], "inject": {"header": "Authorization", "value": "Bearer {secret}"}}
OAUTH = {"method": "oauth", "token_url": "https://auth.example.com/oauth/token"}


def service_of(project, services, name):
    return profile(project.resolved(spec(egress={"default": {"services": services}})), "default")["services"][name]


# --- method: secret ---------------------------------------------------------------------------------------------


def test_a_string_is_short_for_a_secret_credential(project):
    short = service_of(project, {"deploy-api": {**DEPLOY, "credential": "env/DEPLOY_TOKEN"}}, "deploy-api")
    long = service_of(project, {"deploy-api": {**DEPLOY, "credential": {"method": "secret", "secret": "env/DEPLOY_TOKEN"}}}, "deploy-api")
    assert short["credential"] == long["credential"] == {"method": "secret", "secret": "env/DEPLOY_TOKEN"}


def test_a_service_has_no_secret_key_of_its_own_any_more(project):
    """No backward compatibility: the secret is the service's credential."""
    result = project.config(spec(egress={"default": {"services": {"deploy-api": {**DEPLOY, "secret": "env/DEPLOY_TOKEN"}}}}))
    assert result.returncode != 0
    assert "secret" in result.stderr and "credential" in result.stderr


def test_an_object_without_hosts_binds_a_built_in_service_like_a_string(project):
    bound = service_of(project, {"anthropic": {"credential": "env/ANTHROPIC_API_KEY"}}, "anthropic")
    short = service_of(project, {"anthropic": "env/ANTHROPIC_API_KEY"}, "anthropic")
    assert bound == short
    assert bound["hosts"] == ["api.anthropic.com"]


def test_an_object_without_hosts_for_a_service_that_does_not_exist_is_refused(project):
    result = project.config(spec(egress={"default": {"services": {"ghost": {"credential": "env/DEPLOY_TOKEN"}}}}))
    assert result.returncode != 0
    assert "ghost" in result.stderr


def test_a_binding_can_only_name_the_credential(project):
    """Without hosts the object binds; changing what the service is takes a full definition."""
    result = project.config(spec(egress={"default": {"services": {"anthropic": {"credential": "env/ANTHROPIC_API_KEY", "paths": ["/v1/"]}}}}))
    assert result.returncode != 0
    assert "anthropic" in result.stderr and "hosts" in result.stderr


def test_an_unknown_method_is_refused_and_names_the_ones_that_exist(project):
    result = project.config(spec(egress={"default": {"services": {"deploy-api": {**DEPLOY, "credential": {"method": "magic"}}}}}))
    assert result.returncode != 0
    assert '"magic"' in result.stderr and "secret" in result.stderr and "oauth" in result.stderr


def test_a_secret_credential_needs_its_secret(project):
    result = project.config(spec(egress={"default": {"services": {"deploy-api": {**DEPLOY, "credential": {"method": "secret"}}}}}))
    assert result.returncode != 0
    assert "deploy-api" in result.stderr and "secret" in result.stderr


# --- method: oauth ----------------------------------------------------------------------------------------------


def test_an_oauth_service_names_its_token_url_and_injects_no_header_of_its_own(project):
    """The proxy swaps the stand-in bearer token the client sends for the real one: there is no header to configure."""
    service = service_of(project, {"idp": {"hosts": ["api.example.com"], "paths": ["/v1/"], "credential": OAUTH}}, "idp")
    assert service["credential"] == OAUTH
    assert service["paths"] == ["/v1/"]
    assert "inject" not in service and "placeholder" not in service


@pytest.mark.parametrize("extra, word", [
    ({"inject": {"header": "Authorization"}}, "inject"),
    ({"placeholder": "IDP_TOKEN"}, "placeholder"),
])
def test_an_oauth_service_has_no_inject_and_no_placeholder(project, extra, word):
    result = project.config(spec(egress={"default": {"services": {"idp": {"hosts": ["api.example.com"], "credential": OAUTH, **extra}}}}))
    assert result.returncode != 0
    assert "idp" in result.stderr and word in result.stderr


@pytest.mark.parametrize("token_url", [None, "http://auth.example.com/oauth/token", "auth.example.com/oauth/token", "https://*.example.com/token", "https://auth.example.com:8443/token"])
def test_the_token_url_is_an_https_url_on_port_443_of_an_exact_host(project, token_url):
    credential = {"method": "oauth"} if token_url is None else {"method": "oauth", "token_url": token_url}
    result = project.config(spec(egress={"default": {"services": {"idp": {"hosts": ["api.example.com"], "credential": credential}}}}))
    assert result.returncode != 0
    assert "idp" in result.stderr and "token_url" in result.stderr


def test_an_oauth_credential_reads_no_vault(project):
    """The tokens are captured at sign-in and kept by the proxy: nothing is read from a vault, nothing is written to one."""
    result = project.config(spec(egress={"default": {"services": {"idp": {"hosts": ["api.example.com"], "credential": {**OAUTH, "secret": "env/X"}}}}}))
    assert result.returncode != 0
    assert "secret" in result.stderr


def test_chatgpt_is_a_built_in_oauth_service_limited_to_the_api_paths(project):
    """chatgpt.com is also ChatGPT's website: the sign-in's token goes only under /backend-api/, where Codex's calls go."""
    service = service_of(project, {"chatgpt": {"credential": {"method": "oauth"}}}, "chatgpt")
    assert service["hosts"] == ["chatgpt.com"]
    assert service["paths"] == ["/backend-api/"]
    assert service["credential"]["method"] == "oauth"
    assert service["credential"]["token_url"] == "https://auth.openai.com/oauth/token"


def test_chatgpt_cannot_be_bound_to_a_secret(project):
    result = project.config(spec(egress={"default": {"services": {"chatgpt": "env/DEPLOY_TOKEN"}}}))
    assert result.returncode != 0
    assert "chatgpt" in result.stderr and "oauth" in result.stderr


def test_a_secret_service_cannot_be_bound_to_a_sign_in(project):
    result = project.config(spec(egress={"default": {"services": {"anthropic": {"credential": {"method": "oauth"}}}}}))
    assert result.returncode != 0
    assert "anthropic" in result.stderr and "oauth" in result.stderr


def test_two_oauth_services_on_one_host_in_one_profile_are_refused(project):
    """The proxy would use the first by name for the token URL and the bearer swap: the other would never capture a sign-in."""
    copy = {"hosts": ["api.anthropic.com", "mcp-proxy.anthropic.com"], "credential": {"method": "oauth", "token_url": "https://platform.claude.com/v1/oauth/token"}}
    result = project.config(spec(egress={"default": {"services": {"claude": {"credential": {"method": "oauth"}}, "claude-user1": copy}}}))
    assert result.returncode != 0
    assert '"claude"' in result.stderr and '"claude-user1"' in result.stderr and 'cover host "api.anthropic.com"' in result.stderr


def test_two_oauth_services_with_one_token_url_in_one_profile_are_refused(project):
    result = project.config(spec(egress={"default": {"services": {
        "idp-a": {"hosts": ["a.example.com"], "credential": OAUTH},
        "idp-b": {"hosts": ["b.example.com"], "credential": OAUTH},
    }}}))
    assert result.returncode != 0
    assert '"idp-a"' in result.stderr and '"idp-b"' in result.stderr and OAUTH["token_url"] in result.stderr


def test_oauth_services_on_one_host_in_two_profiles_are_accepted(project):
    """One sign-in per service: two people's Claude subscriptions, one profile each."""
    copy = {"hosts": ["api.anthropic.com", "mcp-proxy.anthropic.com"], "credential": {"method": "oauth", "token_url": "https://platform.claude.com/v1/oauth/token"}}
    resolved = project.resolved(spec(egress={"user1": {"services": {"claude": {"credential": {"method": "oauth"}}}}, "user2": {"services": {"claude-user2": copy}}}))
    assert profile(resolved, "user2")["services"]["claude-user2"]["hosts"] == copy["hosts"]


# --- extend: a built-in service under another name -----------------------------------------------------


def test_a_service_can_extend_a_built_in_one_under_its_own_name(project):
    """It gets the built-in's hosts, paths and token and revoke URLs, which stay up to date with egzo, and keeps its own name: its own sign-in."""
    claude = service_of(project, {"claude": {"credential": {"method": "oauth"}}}, "claude")
    copy = service_of(project, {"claude-user1": {"extend": "claude", "credential": {"method": "oauth"}}}, "claude-user1")
    assert copy == claude
    chatgpt = service_of(project, {"chatgpt": {"credential": {"method": "oauth"}}}, "chatgpt")
    assert service_of(project, {"chatgpt-work": {"extend": "chatgpt", "credential": {"method": "oauth"}}}, "chatgpt-work") == chatgpt


def test_a_service_can_extend_a_built_in_secret_service_with_its_own_secret(project):
    bot = service_of(project, {"github-bot": {"extend": "github", "credential": "env/BOT_TOKEN"}}, "github-bot")
    github = service_of(project, {"github": "env/BOT_TOKEN"}, "github")
    assert bot == github


def test_a_secret_service_cannot_be_extended_into_a_sign_in(project):
    result = project.config(spec(egress={"default": {"services": {"github-bot": {"extend": "github", "credential": {"method": "oauth"}}}}}))
    assert result.returncode != 0
    assert '"github-bot"' in result.stderr and "takes a secret, not a sign-in" in result.stderr


def test_extending_an_unknown_service_is_refused_with_a_suggestion(project):
    result = project.config(spec(egress={"default": {"services": {"claude-user1": {"extend": "claud", "credential": {"method": "oauth"}}}}}))
    assert result.returncode != 0
    assert '"claud"' in result.stderr and 'did you mean "claude"' in result.stderr


@pytest.mark.parametrize("extra, word", [
    ({"hosts": ["api.anthropic.com"]}, "hosts"),
    ({"credential": {"method": "oauth", "token_url": "https://auth.example.com/oauth/token"}}, "token_url"),
    ({"credential": {"method": "oauth", "revoke_url": "https://auth.example.com/oauth/revoke"}}, "revoke_url"),
    ({"credential": "env/DEPLOY_TOKEN"}, "oauth"),
    ({"credential": None}, "credential"),
])
def test_extend_keeps_what_the_service_is(project, extra, word):
    """extend is the same service under a new name: only the credential (for a sign-in, `method: oauth` alone), paths and inspect are its own."""
    entry = {"extend": "claude", "credential": {"method": "oauth"}, **extra}
    if entry["credential"] is None:
        del entry["credential"]
    result = project.config(spec(egress={"default": {"services": {"claude-user1": entry}}}))
    assert result.returncode != 0
    assert "claude-user1" in result.stderr and word in result.stderr


@pytest.mark.parametrize("parent", ["own", "inherited"])
def test_a_service_extends_a_built_in_service_only(project, parent):
    """A service of the profile, its own or inherited, is in the profile already: a copy on its hosts would be refused as ambiguous."""
    idp = {"hosts": ["api.example.com"], "credential": OAUTH}
    copy = {"extend": "idp", "credential": {"method": "oauth"}}
    egress = ({"default": {"services": {"idp": idp, "idp-two": copy}}} if parent == "own" else
              {"base": {"services": {"idp": idp}}, "default": {"extend": "base", "services": {"idp-two": copy}}})
    result = project.config(spec(egress=egress))
    assert result.returncode != 0
    assert '"idp-two"' in result.stderr and "built-in" in result.stderr
