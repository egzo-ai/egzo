# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The servers the specs bring along so that they reach nothing on the internet. A fixture that does not do what the specs
rely on makes every spec built on it lie, so each one is checked here, from a client that is not egzo."""

import json

import pytest

from conftest import LABEL_PREFIX, Engine, Result


@pytest.fixture
def ssh_client(ssh_server, engine):
    """Run `ssh` against the server from another container of the same image (it carries the client), with the given key."""

    def run(command, key=None, user=None, extra=()):
        key = ssh_server.private_key if key is None else key
        script = (
            "umask 077; printf '%s\\n' \"$KEY\" > /tmp/key; "
            "ssh -i /tmp/key -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=yes "
            "-o UserKnownHostsFile=/tmp/known -o ConnectTimeout=10 "
            f"-p {ssh_server.port} "
            + " ".join(extra)
            + f" -l {user or ssh_server.user} {ssh_server.host} {command}"
        )
        script = "printf '%s\\n' \"$HOSTKEY\" > /tmp/known; " + script
        return engine.run(
            "run", "--rm", "-e", f"KEY={key.strip()}", "-e", f"HOSTKEY=[{ssh_server.host}]:{ssh_server.port} {ssh_server.host_key}",
            "--entrypoint", "sh", ssh_server.image, "-c", script,
        )

    return run


def test_the_ssh_server_accepts_its_key_and_runs_commands_as_an_unprivileged_user(ssh_client):
    result = ssh_client("id -un")
    assert result.returncode == 0, result.stderr
    assert result.stdout.strip() == "ops"


def test_the_ssh_server_host_key_is_the_one_it_reports(ssh_server, ssh_client):
    """Pinning a host key only means something if the fixture says which key the server really has."""
    assert ssh_server.fingerprint.startswith("SHA256:")
    scanned = ssh_server.inside("ssh-keyscan -t ed25519 127.0.0.1 2>/dev/null > /tmp/scan; ssh-keygen -lf /tmp/scan")
    assert scanned.stdout.split()[1] == ssh_server.fingerprint
    assert ssh_client("true", extra=["-o", "HostKeyAlgorithms=ssh-ed25519"]).returncode == 0


def test_the_ssh_server_refuses_a_key_it_does_not_know(ssh_server, ssh_client):
    private, _public, _fingerprint = ssh_server.keygen()
    refused = ssh_client("true", key=private)
    assert refused.returncode != 0
    assert "Permission denied" in refused.stderr


def test_the_ssh_server_refuses_root_and_passwords(ssh_server, ssh_client):
    assert "Permission denied" in ssh_client("true", user="root").stderr
    assert ssh_server.inside("grep -E '^PasswordAuthentication no' /etc/ssh/sshd_config").returncode == 0


class FakeEngine(Engine):
    """An engine whose answers are scripted, to test the spec helpers' handling of the engine's answers."""

    def __init__(self, answers):
        super().__init__("fake", "docker", "unix:///var/run/docker.sock")
        self.answers = list(answers)
        self.calls = []

    def run(self, *args, **kwargs):
        self.calls.append(tuple(str(arg) for arg in args))
        assert self.answers, f"unexpected engine call: {args}"
        return self.answers.pop(0)


def inspected_container(container_id, name, labels):
    return {"Id": container_id, "Name": "/" + name, "Config": {"Labels": labels}}


def test_the_resource_listing_inspects_listed_ids_and_drops_a_container_that_vanished():
    labels = {f"{LABEL_PREFIX}project": "demo", f"{LABEL_PREFIX}kind": "agent"}
    engine = FakeEngine([
        Result(0, "aaa\nbbb\n", ""),
        Result(1, json.dumps([inspected_container("aaa", "demo-coder-1", labels)]) + "\n", "error: no such object: bbb\n"),
    ])
    found = engine.containers("demo")
    assert engine.calls == [
        ("ps", "-aq", "--filter", "label=ai.egzo.project=demo"),
        ("inspect", "aaa", "bbb"),
    ]
    assert [resource.name for resource in found] == ["demo-coder-1"]
    assert found[0].labels == labels and found[0].raw["Id"] == "aaa"


def test_the_resource_listing_matches_the_short_listed_ids_to_the_full_ids_inspect_answers_with():
    labels = {f"{LABEL_PREFIX}project": "demo", f"{LABEL_PREFIX}kind": "agent"}
    kept, gone = "a" * 64, "b" * 64
    engine = FakeEngine([
        Result(0, f"{kept[:12]}\n{gone[:12]}\n", ""),
        Result(1, json.dumps([inspected_container(kept, "demo-coder-1", labels)]) + "\n", f"error: no such object: {gone[:12]}\n"),
    ])
    found = engine.containers("demo")
    assert [resource.name for resource in found] == ["demo-coder-1"]
    assert found[0].raw["Id"] == kept


def test_the_resource_listing_drops_a_network_docker_says_is_not_found():
    kept = {"Id": "aaa", "Name": "demo_coder-1", "Labels": {f"{LABEL_PREFIX}project": "demo"}}
    engine = FakeEngine([
        Result(0, "aaa\nbbb\n", ""),
        Result(1, json.dumps([kept]) + "\n", "Error response from daemon: network bbb not found\n"),
    ])
    assert [resource.name for resource in engine._list("network", "demo")] == ["demo_coder-1"]


def test_the_resource_listing_reads_the_list_again_when_the_inspect_answer_is_empty():
    labels = {f"{LABEL_PREFIX}project": "demo", f"{LABEL_PREFIX}kind": "control"}
    engine = FakeEngine([
        Result(0, "gone-id\n", ""),
        Result(1, "", "error: no such object: gone-id\n"),
        Result(0, "new-id\n", ""),
        Result(0, json.dumps([inspected_container("new-id", "demo-control-1", labels)]) + "\n", ""),
    ])
    found = engine.containers("demo")
    assert engine.calls == [
        ("ps", "-aq", "--filter", "label=ai.egzo.project=demo"),
        ("inspect", "gone-id"),
        ("ps", "-aq", "--filter", "label=ai.egzo.project=demo"),
        ("inspect", "new-id"),
    ]
    assert [resource.name for resource in found] == ["demo-control-1"]


def test_the_resource_listing_returns_empty_when_every_listed_resource_vanished():
    engine = FakeEngine([
        Result(0, "gone-id\n", ""),
        Result(1, "", "error: no such object: gone-id\n"),
        Result(0, "", ""),
    ])
    assert engine.containers("demo") == []
    assert len(engine.calls) == 3


def test_the_resource_listing_handles_podman_returning_an_empty_list_when_every_listed_resource_vanished():
    engine = FakeEngine([
        Result(0, "gone-id\n", ""),
        Result(125, "[]\n", "Error: no such object: gone-id\n"),
        Result(0, "", ""),
    ])
    assert engine.containers("demo") == []
    assert engine.calls == [
        ("ps", "-aq", "--filter", "label=ai.egzo.project=demo"),
        ("inspect", "gone-id"),
        ("ps", "-aq", "--filter", "label=ai.egzo.project=demo"),
    ]


def test_the_resource_listing_reports_an_inspect_failure_that_is_not_a_vanished_resource():
    engine = FakeEngine([
        Result(0, "aaa\n", ""),
        Result(1, "", "Error: daemon is not responding\n"),
    ])
    with pytest.raises(AssertionError, match="daemon is not responding"):
        engine.containers("demo")
    assert engine.calls == [
        ("ps", "-aq", "--filter", "label=ai.egzo.project=demo"),
        ("inspect", "aaa"),
    ]


def test_the_single_inspect_helper_rejects_a_failed_or_empty_answer():
    engine = FakeEngine([Result(125, "[]\n", "Error: no such object: gone\n")])
    with pytest.raises(AssertionError, match="no such object: gone"):
        engine.inspect("gone")
    engine = FakeEngine([Result(0, "[]\n", "")])
    with pytest.raises(AssertionError, match="no object"):
        engine.inspect("gone")
