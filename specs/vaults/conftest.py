# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Fixtures for the real-backend vault integration suite (not part of the platform specs matrix)."""

import os
import secrets
import shutil

import pytest

from support import Egzo, Project


@pytest.fixture(scope="session")
def egzo():
    configured = os.environ.get("EGZO_BIN")
    binary = os.path.abspath(configured) if configured else shutil.which("egzo")
    if not binary or not os.access(binary, os.X_OK):
        pytest.fail(
            f"egzo binary not found or not executable: {binary or configured or 'egzo'}; "
            "build it (make test-vaults builds bin/egzo) and set EGZO_BIN",
            pytrace=False,
        )
    return Egzo(binary)


@pytest.fixture
def project(tmp_path, egzo):
    return Project(tmp_path / f"vault-spec-{secrets.token_hex(4)}", egzo)
