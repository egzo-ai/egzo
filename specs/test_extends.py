# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""`extends:` (#559): an entry of agents, jobs, workspaces or egress names another entry of its section and is that entry with its own
keys over it, merged as Docker Compose merges: mappings key by key, lists combined (the parent's entries, then the child's, without
duplicates), scalars replaced; `!override` replaces an inherited value whole and `!reset` removes it. An entry whose name starts with a
dot is hidden: a template to extend, checked but never resolved into the project. All of it is the file's reading: `project check
--resolved` shows each entry whole, with no extends and no hidden entry."""

import pytest
import yaml

from support import agent, anthropic_profile, spec

CUSTOM = {"harness": "custom", "image": "alpine"}


def test_an_agent_extends_a_hidden_base_and_the_base_is_not_in_the_project(project):
    resolved = project.resolved(spec(
        egress={"default": anthropic_profile()},
        agents={
            ".base": agent(model="claude-sonnet-5-5", env={"A": "1"}),
            "coder": {"extends": ".base", "env": {"B": "2"}},
        },
    ))
    coder = resolved["agents"]["coder"]
    assert coder["harness"] == "claude-code" and coder["model"] == "claude-sonnet-5-5", coder
    assert coder["env"] == {"A": "1", "B": "2"}, coder
    assert "extends" not in coder
    assert list(resolved["agents"]) == ["coder"], "a hidden entry is never resolved into the project"


def test_mappings_merge_at_every_depth_lists_combine_and_scalars_replace(project):
    base = agent(
        model="claude-sonnet-5-5",
        spawns=["self"],
        settings={"permissions": {"defaultMode": "auto", "allow": ["Read", "Edit"]}, "cleanupPeriodDays": 30},
    )
    child = {"extends": "base", "model": "claude-opus-5-5", "spawns": ["base", "self"], "settings": {"permissions": {"allow": ["Bash", "Read"]}}}
    resolved = project.resolved(spec(egress={"default": anthropic_profile()}, agents={"base": base, "child": child}))
    got = resolved["agents"]["child"]
    assert got["model"] == "claude-opus-5-5"
    assert got["spawns"] == ["self", "base"], "a list combines: the parent's entries, then the child's, without duplicates"
    assert got["settings"] == {"permissions": {"defaultMode": "auto", "allow": ["Read", "Edit", "Bash"]}, "cleanupPeriodDays": 30}, got["settings"]
    assert resolved["agents"]["base"]["model"] == "claude-sonnet-5-5", "a concrete parent stays as it is written"


def test_a_list_of_mappings_drops_only_an_entry_equal_as_a_whole(project):
    read = {"action": "read", "resource": "*", "effect": "allow"}
    edit = {"action": "edit", "resource": "*", "effect": "allow"}
    resolved = project.resolved(spec(agents={
        ".base": agent(harness="opencode", settings={"permissions": [read]}),
        "coder": {"extends": ".base", "settings": {"permissions": [read, edit]}},
    }))
    assert resolved["agents"]["coder"]["settings"]["permissions"] == [read, edit]


def test_extends_follows_a_chain_of_parents(project):
    resolved = project.resolved(spec(agents={
        ".a": {**CUSTOM, "env": {"A": "1"}},
        ".b": {"extends": ".a", "env": {"B": "2"}},
        "c": {"extends": ".b", "env": {"C": "3"}},
    }))
    assert resolved["agents"]["c"]["env"] == {"A": "1", "B": "2", "C": "3"}
    assert list(resolved["agents"]) == ["c"]


def test_override_replaces_an_inherited_value_and_reset_removes_it(project):
    text = """
agents:
  .base:
    harness: codex
    model: gpt-5
    drop_capabilities: false
    cap_add: [NET_ADMIN]
    env: { A: "1", B: "2" }
    settings: { approval_policy: never, model_verbosity: low, sandbox_workspace_write: { network_access: true } }
  coder:
    extends: .base
    model: !reset
    cap_add: !override [SYS_PTRACE]
    env: !override { C: "3" }
    settings: { approval_policy: !reset null, sandbox_workspace_write: !override { writable_roots: [/tmp] } }
"""
    coder = project.resolved(secret_key_line() + text)["agents"]["coder"]
    assert "model" not in coder, coder
    assert coder["cap_add"] == ["SYS_PTRACE"]
    assert coder["env"] == {"C": "3"}
    assert coder["settings"] == {"model_verbosity": "low", "sandbox_workspace_write": {"writable_roots": ["/tmp"]}}, coder["settings"]


def test_a_null_is_a_value_not_a_removal(project):
    """Codex's TOML has no null: one written in a child is handed to its check like any value, and refused."""
    result = project.config(spec(agents={
        ".base": agent(harness="codex", settings={"approval_policy": "never"}),
        "coder": {"extends": ".base", "settings": {"approval_policy": None}},
    }))
    assert result.returncode != 0
    assert "settings: approval_policy" in result.stderr and "null" in result.stderr, result.stderr


def test_jobs_and_workspaces_extend_too(project):
    resolved = project.resolved(spec(
        workspaces={".git": {"git": {"url": "https://github.com/acme/shop.git", "branch": "main"}},
                    "shop": {"extends": ".git"},
                    "docs": {"extends": ".git", "git": {"url": "https://github.com/acme/docs.git"}}},
        agents={"coder": {**CUSTOM, "workspaces": ["shop", "docs"], "jobs": ["lint"]}},
        jobs={".base": {"image": "alpine:3", "timeout": "5m"}, "lint": {"extends": ".base"}},
    ))
    assert set(resolved["workspaces"]) == {"shop", "docs"}
    assert resolved["workspaces"]["docs"]["git"]["url"] == "https://github.com/acme/docs.git"
    assert resolved["workspaces"]["docs"]["git"]["branch"] == "main", "git: merges key by key"
    assert list(resolved["jobs"]) == ["lint"]
    assert resolved["jobs"]["lint"]["image"] == "alpine:3" and resolved["jobs"]["lint"]["timeout"] == "5m"


def test_egress_profiles_extend_with_the_same_merge(project):
    """allow combines; a service merges key by key, so a child changes an inherited service's credential with { credential: ... }, or
    replaces it whole with !override. A hidden profile is not in the project."""
    api = {"hosts": ["api.example.com"], "placeholder": "API_KEY", "headers": ["x-key"], "credential": "env/API_KEY"}
    resolved = project.resolved(spec(egress={
        ".base": {"allow": ["a.example.com"], "services": {"api": api}},
        "default": {"extends": ".base"},
        "tight": {"extends": ".base", "allow": ["b.example.com"], "services": {"api": {"credential": "env/OTHER_KEY"}}},
    }))
    assert ".base" not in resolved["egress"]
    tight = resolved["egress"]["tight"]
    assert tight["allow"] == ["a.example.com", "b.example.com"], tight
    assert tight["services"]["api"]["hosts"] == ["api.example.com"]
    assert tight["services"]["api"]["credential"] == {"method": "secret", "secret": "env/OTHER_KEY"}
    assert resolved["egress"]["default"]["services"]["api"]["credential"] == {"method": "secret", "secret": "env/API_KEY"}


def test_an_egress_service_replaced_whole_with_override(project):
    text = """
egress:
  base:
    services:
      api: { hosts: [api.example.com], placeholder: API_KEY, headers: [x-key], credential: env/API_KEY }
  other:
    extends: base
    services:
      api: !override { hosts: [api.other.example.com], placeholder: API_KEY, headers: [x-key], credential: env/OTHER_KEY }
"""
    other = project.resolved(secret_key_line() + text)["egress"]["other"]
    assert other["services"]["api"]["hosts"] == ["api.other.example.com"]


def test_extends_default_needs_a_written_default(project):
    out = errors(project, "egress:\n  tight:\n    extends: default\n")
    assert 'egzo.yaml:3:14: egress.tight: extends "default", which is not an egress profile' in out, out


# --- errors: each with its place in the file --------------------------------------------------------------------------------------


def secret_key_line():
    """The spec's secret key, as a line of YAML, for a file written as text."""
    return yaml.safe_dump({"secret_key": spec()["secret_key"]})


def errors(project, text):
    project.write(text)
    result = project.run("project", "check")
    assert result.returncode != 0, result.stdout
    return result.stdout + result.stderr


def test_an_unknown_parent_is_reported_where_it_is_named_with_a_suggestion(project):
    out = errors(project, "agents:\n  coder: { harness: custom, image: x }\n  b:\n    extends: codr\n")
    assert 'egzo.yaml:4:14: agents.b: extends "codr", which is not an agent (did you mean "coder"?)' in out, out


def test_a_cycle_is_reported(project):
    out = errors(project, "agents:\n  a: { extends: b }\n  b: { extends: a }\n")
    assert "egzo.yaml:3:17: agents.b: extends makes a cycle: a -> b -> a" in out, out


def test_extends_names_an_entry_of_the_same_section(project):
    out = errors(project, "workspaces:\n  w: {}\nagents:\n  a: { harness: custom, image: x, extends: w }\n")
    assert 'agents.a: extends "w", which is not an agent' in out, out


@pytest.mark.parametrize("name", [".Base", ".", "..", ".-x"])
def test_a_hidden_name_is_a_dot_and_a_name(project, name):
    out = errors(project, f"workspaces:\n  '{name}': {{}}\n")
    assert f'egzo.yaml:2:3: workspaces: "{name}": a hidden workspace is a dot and a name' in out, out


@pytest.mark.parametrize("field, text, noun", [
    ("workspaces", "workspaces:\n  .w: {}\nagents:\n  a: { harness: custom, image: x, workspaces: [.w] }\n", "workspace"),
    ("spawns", "agents:\n  .b: { harness: custom, image: x }\n  a: { harness: custom, image: x, spawns: [.b] }\n", "agent"),
    ("jobs", "jobs:\n  .j: { image: x }\nagents:\n  a: { harness: custom, image: x, jobs: [.j] }\n", "job"),
])
def test_a_hidden_entry_cannot_be_used_where_a_concrete_one_is_needed(project, field, text, noun):
    out = errors(project, text)
    assert f"agents.a.{field}: " in out and f"is a hidden {noun}: it can only be extended, and is never used itself" in out, out


def test_a_hidden_egress_profile_cannot_be_an_agents_or_a_jobs_profile(project):
    out = errors(project, "egress:\n  .p: {}\nagents:\n  a: { harness: custom, image: x, egress: .p }\n"
                          "jobs:\n  j: { image: x, egress: .p }\n")
    assert 'egzo.yaml:4:43: agents.a.egress: ".p" is a hidden egress profile' in out, out
    assert 'egzo.yaml:6:26: jobs.j.egress: ".p" is a hidden egress profile' in out, out


def test_a_hidden_entry_is_checked_even_when_nothing_extends_it(project):
    out = errors(project, "agents:\n  .base:\n    harness: custom\n    bogus: 1\n")
    assert 'egzo.yaml:4:5: agents..base: unknown key "bogus"' in out, out


def test_a_string_over_an_inherited_service_says_how_to_merge_or_replace_it(project):
    out = errors(project, "egress:\n  base:\n    services:\n      api: { hosts: [a.example.com] }\n  other:\n    extends: base\n"
                          "    services:\n      api: env/KEY\n")
    assert ("egzo.yaml:8:12: egress.other.services.api: a single value cannot merge with the mapping it inherits: write !override before it "
            "to replace it, or { credential: env/KEY } to change only its credential") in out, out


def test_a_list_over_a_mapping_cannot_merge(project):
    out = errors(project, "agents:\n  .b: { harness: custom, image: x, env: { A: x } }\n  a: { extends: .b, env: [A] }\n")
    assert "agents.a.env: a list cannot merge with the mapping it inherits: write !override before it to replace it" in out, out


@pytest.mark.parametrize("text, where, tag", [
    ("agents:\n  a:\n    harness: custom\n    cap_add: !override [X]\n", "egzo.yaml:4:14: agents.a.cap_add", "!override"),
    ("agents:\n  .b: { harness: custom }\n  a:\n    extends: .b\n    model: !reset\n", "egzo.yaml:5:12: agents.a.model", "!reset"),
    ("agents:\n  .b: { harness: custom, env: { A: x } }\n  a:\n    extends: .b\n    env: !override { A: !reset }\n", "agents.a.env.A", "!reset"),
    ("name: !override x\n", "egzo.yaml:1:7: name", "!override"),
])
def test_override_and_reset_are_only_for_a_key_an_entry_inherits(project, text, where, tag):
    out = errors(project, text)
    assert f"{where}: {tag} is only for a key an entry inherits through extends:" in out, out


def test_any_other_tag_is_an_error(project):
    out = errors(project, "agents:\n  a:\n    harness: !custom custom\n")
    assert "egzo.yaml:3:14: agents.a.harness: unknown tag !custom: the file takes only !override and !reset" in out, out


def test_the_old_extend_key_says_it_was_renamed(project):
    out = errors(project, "egress:\n  default: {}\n  other:\n    extend: default\n")
    assert "egzo.yaml:4:5: egress.other: extend: was renamed extends:" in out, out


def test_yaml_merge_keys_stay_refused(project):
    out = errors(project, "agents:\n  a: &a { harness: custom, image: x }\n  b:\n    <<: *a\n")
    assert 'unknown key "<<"' in out, out


@pytest.mark.parametrize("tag", ["!!override", "!!foo", "!<foo>"])
def test_only_yamls_core_tags_are_accepted_besides_override_and_reset(project, tag):
    out = errors(project, f"agents:\n  .b: {{ harness: custom }}\n  a:\n    extends: .b\n    model: {tag} x\n")
    assert "egzo.yaml:5:12: agents.a.model: unknown tag" in out, out


def test_a_tag_on_an_entry_itself_is_an_error(project):
    out = errors(project, "agents:\n  .b: { harness: custom }\n  a: !override\n    extends: .b\n")
    assert "egzo.yaml:3:6: agents.a: !override is only for a key an entry inherits through extends:" in out, out


def test_a_key_written_twice_in_an_extending_entry_is_an_error(project):
    out = errors(project, "agents:\n  .b: { harness: custom }\n  .c: { harness: custom }\n  a:\n    extends: .b\n    extends: .c\n")
    assert 'egzo.yaml:6:5: agents.a: mapping key "extends" already defined at line 5' in out, out
    assert "unknown key" not in out, out


def test_a_hidden_entry_written_twice_is_an_error(project):
    out = errors(project, "agents:\n  .b: { harness: custom }\n  .b: { harness: claude-code }\n  a:\n    extends: .b\n")
    assert 'egzo.yaml:3:3: agents: mapping key ".b" already defined at line 2' in out, out
