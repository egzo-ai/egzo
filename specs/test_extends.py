# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""`extends:` (#559): an entry of agents, jobs, workspaces or egress names another entry of its section and is that entry with its own
keys over it. Mappings merge key by key, sequences and scalars replace, `key: null` removes an inherited key. An entry whose name starts
with a dot is hidden: a template to extend, checked but never resolved into the project. All of it is the file's reading:
`project check --resolved` shows each entry whole, with no extends and no hidden entry."""

import pytest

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


def test_mappings_merge_at_every_depth_and_sequences_and_scalars_replace(project):
    base = agent(
        model="claude-sonnet-5-5",
        spawns=["self"],
        settings={"permissions": {"defaultMode": "auto", "allow": ["Read"]}, "cleanupPeriodDays": 30},
    )
    child = {"extends": "base", "model": "claude-opus-5-5", "spawns": ["base"], "settings": {"permissions": {"allow": ["Bash"]}}}
    resolved = project.resolved(spec(egress={"default": anthropic_profile()}, agents={"base": base, "child": child}))
    got = resolved["agents"]["child"]
    assert got["model"] == "claude-opus-5-5"
    assert got["spawns"] == ["base"], "a sequence replaces the parent's"
    assert got["settings"] == {"permissions": {"defaultMode": "auto", "allow": ["Bash"]}, "cleanupPeriodDays": 30}, got["settings"]
    assert resolved["agents"]["base"]["model"] == "claude-sonnet-5-5", "a concrete parent stays as it is written"


def test_extends_follows_a_chain_of_parents(project):
    resolved = project.resolved(spec(agents={
        ".a": {**CUSTOM, "env": {"A": "1"}},
        ".b": {"extends": ".a", "env": {"B": "2"}},
        "c": {"extends": ".b", "env": {"C": "3"}},
    }))
    assert resolved["agents"]["c"]["env"] == {"A": "1", "B": "2", "C": "3"}
    assert list(resolved["agents"]) == ["c"]


def test_a_null_removes_an_inherited_key_before_anything_checks_the_entry(project):
    """A null that removes a key is gone before the harness checks settings: Codex, whose TOML has no null, never sees it."""
    resolved = project.resolved(spec(agents={
        ".base": agent(harness="codex", model="gpt-5", env={"A": "1", "B": "2"}, settings={"approval_policy": "never", "model_verbosity": "low"}),
        "coder": {"extends": ".base", "model": None, "env": {"A": None}, "settings": {"approval_policy": None}},
    }))
    coder = resolved["agents"]["coder"]
    assert "model" not in coder, coder
    assert coder["env"] == {"B": "2"}
    assert coder["settings"] == {"model_verbosity": "low"}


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
    """allow is a sequence: the child's replaces the parent's. A hidden profile is not in the project."""
    resolved = project.resolved(spec(egress={
        ".base": {"allow": ["a.example.com"], "services": {"api": {"hosts": ["api.example.com"], "placeholder": "API_KEY",
                                                                     "headers": ["x-key"], "credential": "env/API_KEY"}}},
        "default": {"extends": ".base"},
        "tight": {"extends": ".base", "allow": ["b.example.com"], "services": {"api": {"credential": "env/OTHER_KEY"}}},
    }))
    assert ".base" not in resolved["egress"]
    tight = resolved["egress"]["tight"]
    assert tight["allow"] == ["b.example.com"], tight
    assert tight["services"]["api"]["hosts"] == ["api.example.com"]


# --- errors: each with its place in the file --------------------------------------------------------------------------------------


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


def test_the_old_extend_key_says_it_was_renamed(project):
    out = errors(project, "egress:\n  default: {}\n  other:\n    extend: default\n")
    assert "egzo.yaml:4:5: egress.other: extend: was renamed extends:" in out, out


def test_yaml_merge_keys_stay_refused(project):
    out = errors(project, "agents:\n  a: &a { harness: custom, image: x }\n  b:\n    <<: *a\n")
    assert 'unknown key "<<"' in out, out
