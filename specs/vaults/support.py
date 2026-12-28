# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Helpers for the real-backend vault integration suite: runs the built egzo binary on tiny projects."""

import os
import re
import subprocess
from dataclasses import dataclass
from pathlib import Path

import yaml

SECRET_KEY_VARIABLE = "EGZO_VAULT_TEST_KEY"
SECRET_KEY_VALUE = "vault-integration-secret-key-0123456789abcdef"
AMBIENT_PROXIES = ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy")


@dataclass
class Result:
    returncode: int
    stdout: str
    stderr: str


class Egzo:
    """Runs the built egzo binary."""

    def __init__(self, binary):
        self.binary = binary

    def run(self, *args, cwd=None, env=None, timeout=120):
        environment = dict(os.environ)
        for name in (*AMBIENT_PROXIES, "BW_SESSION"):
            environment.pop(name, None)
        environment["NO_COLOR"] = "1"
        environment[SECRET_KEY_VARIABLE] = SECRET_KEY_VALUE
        environment.update(env or {})
        completed = subprocess.run(
            [self.binary, *map(str, args)],
            cwd=cwd,
            env=environment,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            errors="replace",
            timeout=timeout,
        )
        return Result(completed.returncode, completed.stdout, completed.stderr)


class Project:
    def __init__(self, root, egzo):
        self.root = Path(root)
        self.root.mkdir(parents=True)
        self.egzo = egzo

    def write(self, document):
        (self.root / "egzo.yaml").write_text(yaml.safe_dump(document, sort_keys=False))
        return self.root

    def check(self, env=None, timeout=120):
        return self.egzo.run("project", "check", cwd=self.root, env=env, timeout=timeout)


def spec(**sections):
    document = {"secret_key": f"env/{SECRET_KEY_VARIABLE}"}
    document.update(sections)
    return document


def uses(*refs, backend=None):
    services = {
        f"svc{i}": {
            "hosts": [f"svc{i}.example.com"],
            "placeholder": f"SVC{i}_KEY",
            "headers": ["X-Key"],
            "credential": ref,
        }
        for i, ref in enumerate(refs)
    }
    sections = {"egress": {"default": {"services": services}}}
    if backend:
        sections["vaults"] = {"main": {"backend": backend}}
    return sections


def rows(result):
    """The secret lines of `egzo project check` as {reference: line}."""
    found = {}
    for line in result.stdout.splitlines():
        match = re.match(r"(?:ok|warn|fail)\s+secret (.+?) (is .*)$", line)
        if match:
            found[match.group(1)] = line
    return found
