# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The project's secret key (`secret_key`): every project names one, read from a vault like any secret. It seals what egzo keeps at rest
(the CA's private key first). What the file must say about it; what happens at rest is in `project/test_project_secret_key.py`."""

import re

import pytest

from support import SECRET_KEY, SECRET_KEY_VARIABLE, spec, uses


def key_line(result):
    """The `project check` line about the secret key's secret."""
    return next(line for line in result.stdout.splitlines() if re.match(rf"(?:ok|warn|fail)\s+secret env/{SECRET_KEY_VARIABLE} ", line))


def test_a_file_that_reads_the_environment_is_told_to_set_a_variable(project):
    result = project.config(spec(secret_key=None, **uses("env/TOKEN")))
    assert result.returncode != 0
    assert "secret_key: env/EGZO_PROJECT_SECRET_KEY" in result.stderr and "$(openssl rand -hex 32)" in result.stderr
    assert "vaults:" not in result.stderr


def test_the_secret_key_is_a_secret_reference_listed_with_the_others(project):
    resolved = project.resolved(spec(**uses("env/TOKEN")))
    assert resolved["secret_key"] == SECRET_KEY["secret_key"]
    assert resolved["vaults"]["env"]["secrets"] == sorted([SECRET_KEY_VARIABLE, "TOKEN"])


@pytest.mark.parametrize("reference, word", [("ghost/KEY", "ghost"), ("env/NOT-A-NAME", "NOT-A-NAME"), ("no-slash", "no-slash")])
def test_the_secret_key_follows_the_rules_of_any_secret_reference(project, reference, word):
    result = project.config(spec(secret_key=reference))
    assert result.returncode != 0
    assert "secret_key" in result.stderr and word in result.stderr


def test_project_check_reads_the_secret_key_and_refuses_one_shorter_than_32_bytes(project):
    project.write(spec())
    good = project.sh("project check")
    assert good.returncode == 0, good.stdout + good.stderr
    assert key_line(good).startswith("ok")

    short = project.sh("project check", env={SECRET_KEY_VARIABLE: "x" * 31})
    assert short.returncode == 1
    line = key_line(short)
    assert line.startswith("fail") and "32 bytes" in line
    assert "x" * 31 not in short.stdout + short.stderr

    missing = project.sh("project check", env={SECRET_KEY_VARIABLE: ""})
    assert missing.returncode == 1 and key_line(missing).startswith("fail")


