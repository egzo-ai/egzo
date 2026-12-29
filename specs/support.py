# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Small builders so specs read as the YAML they describe."""

# Every project names a secret key. A spec's file reads it from the environment variable below, through the built-in
# vault `env`, which no file declares; every project of the specs has the variable set (conftest.Project).
SECRET_KEY_VARIABLE = "EGZO_SPEC_SECRET_KEY"
SECRET_KEY_VALUE = "spec-secret-key-" + "0123456789abcdef" * 3
SECRET_KEY = {"secret_key": f"env/{SECRET_KEY_VARIABLE}"}

GIT_WORKSPACE = {"repo": {"git": {"url": "https://github.com/acme/shop.git"}}}


def spec(**sections):
    """An egzo.yaml as a dict, with the spec secret key unless `secret_key` is given (None leaves it out)."""
    document = {"secret_key": SECRET_KEY["secret_key"]}
    document.update(sections)
    if document["secret_key"] is None:
        del document["secret_key"]
    return document


def uses(*refs, backend="env"):
    """The vault and egress sections of a file that refers to the secrets `refs`: a service per secret, which declares it.
    The env backend is the built-in vault `env` (`env/NAME`, nothing declared); any other is the vault `main` (`main/NAME`)."""
    services = {f"svc{i}": {"hosts": [f"svc{i}.example.com"], "placeholder": f"SVC{i}_KEY", "headers": ["X-Key"], "credential": ref}
                for i, ref in enumerate(refs)}
    sections = {"egress": {"default": {"services": services}}}
    if backend != "env":
        sections["vaults"] = {"main": {"backend": backend}}
    return sections


def agent(**fields):
    """An agent definition; claude-code unless overridden."""
    definition = {"harness": "claude-code"}
    definition.update(fields)
    return definition


# The settings: a template gives each harness so that it runs tools without asking anyone, as docs/harnesses.md shows for an unattended
# agent: the specs that let a scripted model run commands use them. Without them each harness runs with its own defaults. pi needs none:
# it has no approval prompts.
UNATTENDED = {
    "claude-code": {"permissions": {"defaultMode": "bypassPermissions"}, "skipDangerousModePermissionPrompt": True},
    "codex": {"approval_policy": "never"},
    "opencode": {"permissions": [{"action": "*", "resource": "*", "effect": "allow"}]},
}


def custom(image, **fields):
    """An agent that runs any image as given: the stand-in for a harness in specs that need a running container."""
    return agent(harness="custom", image=image, **fields)


# A service of the file's own with a secret. The built-in service is `github`, and a model provider is an entry of providers:
# (test_providers.py); this one is for the specs about services.
KEY_SERVICE = {"hosts": ["api.anthropic.com"], "placeholder": "ANTHROPIC_API_KEY", "headers": ["x-api-key"], "credential": "env/ANTHROPIC_API_KEY"}


def anthropic_profile(**extra):
    """A profile that reaches Anthropic's API with a service of its own."""
    profile = {
        "allow": ["platform.claude.com"],
        "services": {"anthropic": KEY_SERVICE},
    }
    profile.update(extra)
    return profile


def mounts(resolved, agent_name):
    """The resolved workspaces of an agent, keyed by mount path."""
    return {m["mount"]: m for m in resolved["agents"][agent_name]["workspaces"]}


def profile(resolved, name):
    return resolved["egress"][name]


def table(output):
    """Rows of a column-aligned table (as `egzo ps` and `egzo messages` print them) as dicts."""
    import re

    lines = output.splitlines()
    if not lines:
        return []
    starts = [m.start() for m in re.finditer(r"\S+", lines[0]) if m.start() == 0 or lines[0][m.start() - 1] == " "]
    names = lines[0].split()
    rows = []
    for line in lines[1:]:
        cells = [line[a:b].strip() for a, b in zip(starts, starts[1:] + [None])]
        rows.append(dict(zip(names, cells)))
    return rows
