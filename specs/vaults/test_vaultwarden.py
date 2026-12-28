# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Real Vaultwarden and bw integration for the vault backends, run through the built egzo binary.

Enabled with EGZO_VAULT_VAULTWARDEN=1. A disabled backend skips; an enabled backend with missing prerequisites fails
clearly. The fixture starts a pinned local Vaultwarden container behind TLS and seeds it with the real bw CLI.
"""

import os

import pytest

from support import Project, rows, spec, uses
from vaultwarden import (
    FIXTURE_CUSTOM,
    FIXTURE_NOTE_LINES,
    FIXTURE_NOTES,
    FIXTURE_PASSWORD,
    FIXTURE_REPROMPT_PASSWORD,
    FIXTURE_SSH_FINGERPRINT,
    FIXTURE_SSH_PRIVATE,
    FIXTURE_SSH_PUBLIC,
    FIXTURE_TOTP,
    FIXTURE_TRASHED_PASSWORD,
    FIXTURE_URI,
    FIXTURE_USER,
    VaultwardenServer,
)

pytestmark = pytest.mark.skipif(
    not os.environ.get("EGZO_VAULT_VAULTWARDEN"),
    reason="disabled: set EGZO_VAULT_VAULTWARDEN=1 to start local Vaultwarden and run the real bw fixture",
)


@pytest.fixture(scope="module")
def vaultwarden():
    try:
        with VaultwardenServer() as server:
            yield server
    except RuntimeError as error:
        pytest.fail(str(error), pytrace=False)


SET_REFS = (
    "username",
    "password",
    "custom_text",
    "notes",
    "uri",
    "totp",
    "linked_user",
    "linked_pass",
)
SHORT_FIELDS = [
    ("username", len(FIXTURE_USER)),
    ("password", len(FIXTURE_PASSWORD)),
    ("custom_text", len(FIXTURE_CUSTOM)),
    ("notes", len(FIXTURE_NOTES)),
    ("uri", len(FIXTURE_URI)),
    ("totp", len(FIXTURE_TOTP)),
    ("linked_user", len(FIXTURE_USER)),
    ("linked_pass", len(FIXTURE_PASSWORD)),
    ("public_key", len(FIXTURE_SSH_PUBLIC)),
    ("fingerprint", len(FIXTURE_SSH_FINGERPRINT)),
]


def test_project_check_reports_real_vaultwarden_states_without_values(project, vaultwarden):
    set_refs = [
        f"main/{vaultwarden.login_id}/password",
        *[f"main/egzo-vault-fixture/{field}" for field in SET_REFS],
        "main/egzo-vault-ssh/private_key",
        "main/egzo-vault-ssh/public_key",
        "main/egzo-vault-ssh/fingerprint",
    ]
    refs = [
        *set_refs,
        "main/egzo-vault-fixture/empty_field",
        "main/egzo-vault-fixture/missing_field",
        "main/No Such Item/password",
        "main/egzo-vault-fixture/dup",
        "main/egzo-vault-reprompt/password",
        f"main/{vaultwarden.trash_id}/password",
    ]
    project.write(spec(**uses(*refs, backend="vaultwarden")))
    result = project.check(env=vaultwarden.env, timeout=300)
    assert result.returncode == 1, result.stdout + result.stderr
    found = rows(result)
    for ref in set_refs:
        assert "is set" in found[ref], found.get(ref, "")
    assert "is empty" in found["main/egzo-vault-fixture/empty_field"]
    assert "is missing" in found["main/egzo-vault-fixture/missing_field"]
    missing_item = found["main/No Such Item/password"]
    assert "is missing" in missing_item and "bw sync" in missing_item
    assert "is unreadable" in found["main/egzo-vault-fixture/dup"] and "matches 2 fields" in found["main/egzo-vault-fixture/dup"]
    assert "is unreadable" in found["main/egzo-vault-reprompt/password"] and "re-prompt" in found["main/egzo-vault-reprompt/password"]
    trashed = found[f"main/{vaultwarden.trash_id}/password"]
    assert "is missing" in trashed and "trash" in trashed
    output = result.stdout + result.stderr
    for value in (
        FIXTURE_USER,
        FIXTURE_PASSWORD,
        FIXTURE_CUSTOM,
        *FIXTURE_NOTE_LINES,
        FIXTURE_TOTP,
        FIXTURE_URI,
        FIXTURE_SSH_PRIVATE,
        FIXTURE_SSH_PUBLIC,
        FIXTURE_SSH_FINGERPRINT,
        FIXTURE_REPROMPT_PASSWORD,
        FIXTURE_TRASHED_PASSWORD,
    ):
        assert value not in output


@pytest.mark.parametrize("field,length", SHORT_FIELDS)
def test_project_check_short_secret_key_exposes_real_vaultwarden_value_lengths(project, vaultwarden, field, length):
    ref = f"main/egzo-vault-fixture/{field}" if field in SET_REFS else f"main/egzo-vault-ssh/{field}"
    project.write(spec(secret_key=ref, vaults={"main": {"backend": "vaultwarden"}}))
    result = project.check(env=vaultwarden.env, timeout=300)
    row = rows(result)[ref]
    assert "is too short:" in row and f"{length} bytes" in row, row
    for value in (FIXTURE_USER, FIXTURE_PASSWORD, FIXTURE_CUSTOM, *FIXTURE_NOTE_LINES, FIXTURE_TOTP, FIXTURE_URI):
        assert value not in result.stdout + result.stderr


def test_project_check_without_a_bw_session_is_a_global_error(project, vaultwarden):
    project.write(spec(**uses("main/egzo-vault-fixture/password", backend="vaultwarden")))
    env = {key: value for key, value in vaultwarden.env.items() if key != "BW_SESSION"}
    result = project.check(env=env, timeout=300)
    output = result.stdout + result.stderr
    assert result.returncode != 0
    assert "locked" in output.lower() or "not logged in" in output.lower()
    assert FIXTURE_PASSWORD not in output


def test_project_check_names_a_missing_bw_program_as_a_global_error(project, vaultwarden, tmp_path):
    empty_path = tmp_path / "empty-path"
    empty_path.mkdir()
    project.write(spec(**uses("main/egzo-vault-fixture/password", backend="vaultwarden")))
    result = project.check(env={**vaultwarden.env, "PATH": str(empty_path)})
    output = result.stdout + result.stderr
    assert result.returncode != 0
    assert "bw" in output and "not found on PATH" in output
    assert FIXTURE_PASSWORD not in output
