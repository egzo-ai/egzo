# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Real pass and gpg integration for the vault backends, run through the built egzo binary.

Enabled with EGZO_VAULT_PASS=1. Disabled backends skip; an enabled backend with missing prerequisites fails clearly.
"""

import os
import shutil
import subprocess

import pytest

from support import rows, spec, uses

PASS_SECRET = "real-pass-first-line-must-not-leak"
PASS_NOTES = "notes-line-must-not-leak"
PASS_SHORT = "pass-first-line"
PASS_SHORT_NOTES = "notes-on-the-second-line-must-not-be-counted"

pytestmark = pytest.mark.skipif(
    not os.environ.get("EGZO_VAULT_PASS"),
    reason="disabled: set EGZO_VAULT_PASS=1 to run the real pass fixture",
)


def run_pass(args, env, input=None):
    completed = subprocess.run(args, env=env, input=input, text=True, capture_output=True)
    if completed.returncode != 0:
        pytest.fail(f"{args[0]} {' '.join(args[1:])} failed: {completed.stderr.strip()}", pytrace=False)
    return completed


@pytest.fixture(scope="module")
def pass_store(tmp_path_factory):
    for tool in ("pass", "gpg", "gpgconf"):
        if not shutil.which(tool):
            pytest.fail(f"EGZO_VAULT_PASS=1 requires {tool} on PATH", pytrace=False)
    root = tmp_path_factory.mktemp("pass")
    store = root / "store"
    gnupg = root / "gnupg"
    gnupg.mkdir(mode=0o700)
    env = {**os.environ, "PASSWORD_STORE_DIR": str(store), "GNUPGHOME": str(gnupg)}
    install = shutil.which("gpgconf")
    try:
        run_pass(
            [
                "gpg", "--batch", "--pinentry-mode", "loopback", "--passphrase", "",
                "--quick-generate-key", "egzo vault test <vault-test@egzo.invalid>", "default", "default", "never",
            ],
            env,
        )
        listing = run_pass(
            ["gpg", "--batch", "--with-colons", "--list-secret-keys", "--fingerprint"], env
        ).stdout
        fingerprint = next(
            (line.split(":")[9] for line in listing.splitlines() if line.startswith("fpr:")), ""
        )
        if not fingerprint:
            pytest.fail("EGZO_VAULT_PASS=1 could not create a throwaway gpg key", pytrace=False)
        run_pass(["pass", "init", fingerprint], env)
        run_pass(["pass", "insert", "-m", "company/set"], env, input=f"{PASS_SECRET}\n{PASS_NOTES}\n")
        run_pass(["pass", "insert", "-m", "company/empty"], env, input="\n")
        run_pass(["pass", "insert", "-m", "company/short"], env, input=f"{PASS_SHORT}\n{PASS_SHORT_NOTES}\n")
        run_pass(["pass", "insert", "-m", "company/dir/child"], env, input="child-value\n")
        yield {"PASSWORD_STORE_DIR": str(store), "GNUPGHOME": str(gnupg)}
    finally:
        subprocess.run([install, "--kill", "gpg-agent"], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def test_project_check_reports_real_pass_states_without_values(project, pass_store):
    refs = ["main/company/set", "main/company/empty", "main/company/missing", "main/company/dir"]
    project.write(spec(**uses(*refs, backend="pass")))
    result = project.check(env=pass_store)
    assert result.returncode == 1, result.stdout + result.stderr
    found = rows(result)
    assert "is set" in found["main/company/set"]
    assert "is empty" in found["main/company/empty"]
    assert "is missing" in found["main/company/missing"]
    assert "not in the password store" in found["main/company/missing"]
    assert "is missing" in found["main/company/dir"] and "directory" in found["main/company/dir"]
    output = result.stdout + result.stderr
    assert PASS_SECRET not in output and PASS_NOTES not in output


def test_project_check_succeeds_when_every_real_pass_secret_is_set(project, pass_store):
    project.write(spec(**uses("main/company/set", "main/company/dir/child", backend="pass")))
    result = project.check(env=pass_store)
    assert result.returncode == 0, result.stdout + result.stderr
    found = rows(result)
    assert "is set" in found["main/company/set"]
    assert "is set" in found["main/company/dir/child"]
    assert PASS_SECRET not in result.stdout + result.stderr


def test_project_check_short_secret_key_shows_only_the_first_line_length(project, pass_store):
    project.write(spec(secret_key="main/company/short", vaults={"main": {"backend": "pass"}}))
    result = project.check(env=pass_store)
    row = rows(result)["main/company/short"]
    assert "is too short:" in row and f"{len(PASS_SHORT)} bytes" in row, row
    output = result.stdout + result.stderr
    assert PASS_SHORT not in output and PASS_SHORT_NOTES not in output
    assert f"{len(PASS_SHORT) + 1 + len(PASS_SHORT_NOTES)} bytes" not in output


def test_project_check_names_a_missing_pass_program_as_a_global_error(project, tmp_path):
    empty_path = tmp_path / "empty-path"
    empty_path.mkdir()
    project.write(spec(**uses("main/company/set", backend="pass")))
    result = project.check(env={"PATH": str(empty_path)})
    output = result.stdout + result.stderr
    assert result.returncode != 0
    assert "pass" in output and "not found on PATH" in output
    assert PASS_SECRET not in output
