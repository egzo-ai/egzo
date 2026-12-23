# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Small builders so specs read as the YAML they describe."""

import os
import stat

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
# agent: the specs that let a scripted model run commands use them. Without them each harness runs with its own defaults.
UNATTENDED = {
    "claude-code": {"permissions": {"defaultMode": "bypassPermissions"}, "skipDangerousModePermissionPrompt": True},
    "codex": {"approval_policy": "never"},
    "opencode": {"permissions": [{"action": "*", "resource": "*", "effect": "allow"}]},
    "pi": {},  # pi has no approval prompts: it runs tools unasked with its defaults
}


def custom(image, **fields):
    """An agent that runs any image as given: the stand-in for a harness in specs that need a running container."""
    return agent(harness="custom", image=image, **fields)


def anthropic_profile(**extra):
    """The profile that lets an agent reach its model API."""
    profile = {
        "allow": ["platform.claude.com"],
        "services": {"anthropic": "env/ANTHROPIC_API_KEY"},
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


PASS_STUB = """#!/bin/sh
# A stand-in for `pass`: serves entries from $PASS_STUB_STORE and records every call.
printf '%s\\t%s\\n' "$*" "${PASSWORD_STORE_DIR-unset}" >> "$PASS_STUB_LOG"
command=$1
shift
name=
for argument; do case $argument in -*) ;; *) name=$argument ;; esac; done
file="$PASS_STUB_STORE/$name"
case $command in
  show) if [ -d "$file" ]; then printf '%s\\n\\342\\224\\224\\342\\224\\200\\342\\224\\200 entry\\n' "$name"; elif [ -f "$file" ]; then cat "$file"; else echo "Error: $name is not in the password store." >&2; exit 1; fi ;;
  *) echo "pass stub: unsupported command $command" >&2; exit 2 ;;
esac
"""


class FakePass:
    """A `pass` on PATH that keeps its entries in a directory, so specs need no gpg key. egzo runs `pass`
    directly, so what the specs check is the call: which command, which entry name, which environment."""

    def __init__(self, root, **entries):
        self.store = root / "store"
        self.log = root / "calls.log"
        self.bin = root / "bin"
        self.bin.mkdir(parents=True)
        self.store.mkdir()
        self.log.touch()
        executable = self.bin / "pass"
        executable.write_text(PASS_STUB)
        executable.chmod(executable.stat().st_mode | stat.S_IXUSR)
        for name, value in entries.items():
            self.put(name, value)

    @property
    def env(self):
        """The environment that puts the stand-in first on PATH."""
        return {"PATH": f"{self.bin}{os.pathsep}{os.environ['PATH']}", "PASS_STUB_STORE": str(self.store), "PASS_STUB_LOG": str(self.log)}

    def put(self, name, value):
        entry = self.store / name
        entry.parent.mkdir(parents=True, exist_ok=True)
        entry.write_text(value)

    def get(self, name):
        entry = self.store / name
        return entry.read_text() if entry.exists() else None

    def calls(self):
        """Every call so far, as (arguments, PASSWORD_STORE_DIR as pass saw it)."""
        rows = [line.split("\t") for line in self.log.read_text().splitlines()]
        return [(arguments.split(), store_dir) for arguments, store_dir in rows]
