# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The diagnostics specs/agentapi.py adds to a connect timeout, checked without an engine."""

import json
from types import SimpleNamespace

import pytest

from agentapi import Agent
from conftest import Result


class FakeDiagnosticsEngine:
    def __init__(self):
        self.exec_results = []
        self.log_calls = 0
        self.inspect_calls = []

    def exec(self, container, *command, detach=False):
        script = command[-1] if command else ""
        if "curl -v" in script:
            return Result(
                0,
                "== ip neigh ==\n10.0.0.2 lladdr aa:bb:cc:dd:ee:ff REACHABLE\n"
                "== ip route ==\ndefault via 10.0.0.1 dev eth0\n"
                "== /etc/hosts ==\n10.0.0.2\tcontrol\n"
                "== curl -v control /healthz ==\n*   Trying 10.0.0.2:7777...\n",
                "",
            )
        return self.exec_results.pop(0)

    def containers(self, project):
        return [
            SimpleNamespace(name="demo-control-1", labels={"ai.egzo.service": "control"}),
            SimpleNamespace(name="demo-coder-1", labels={"ai.egzo.kind": "agent", "ai.egzo.instance": "coder-1"}),
        ]

    def inspect(self, container):
        self.inspect_calls.append(container)
        if container == "demo-control-1":
            return {
                "State": {"Status": "running", "Running": True},
                "NetworkSettings": {"Networks": {"demo_net": {"IPAddress": "10.0.0.2", "MacAddress": "aa:bb:cc:dd:ee:ff", "Gateway": "10.0.0.1"}}},
            }
        if container == "demo-coder-1":
            return {"NetworkSettings": {"Networks": {"demo_net": {"IPAddress": "10.0.0.3", "MacAddress": "11:22:33:44:55:66"}}}}
        raise AssertionError(container)

    def run(self, *args):
        self.log_calls += 1
        assert args[:1] == ("logs",), args
        return Result(0, "\n".join(f"log line {i}" for i in range(100)) + "\n", "")


class FakeProject:
    name = "demo"

    @staticmethod
    def container(instance):
        return f"demo-{instance}"


def make_agent(engine):
    agent = Agent(engine, FakeProject(), "coder-1")
    agent._container_name = "demo-coder-1"
    return agent


def test_an_mcp_connect_timeout_reports_agent_and_engine_diagnostics():
    engine = FakeDiagnosticsEngine()
    engine.exec_results = [Result(28, "", "curl: (28) Connection timed out after 10001 milliseconds\n")]
    with pytest.raises(AssertionError) as failure:
        make_agent(engine).mcp("tools/list")
    message = str(failure.value)
    for needed in (
        "ip neigh", "10.0.0.2 lladdr", "ip route", "default via 10.0.0.1", "/etc/hosts", "curl -v", "/healthz",
        "agent networks", "10.0.0.3", "control inspect", "running", "aa:bb:cc:dd:ee:ff", "demo_net",
        "control logs, last 50 lines", "log line 99",
    ):
        assert needed in message, f"{needed!r} missing from:\n{message}"
    assert "log line 49" not in message, "control logs were not cut to the last 50 lines"


def test_a_calls_connect_timeout_reports_the_same_diagnostics():
    engine = FakeDiagnosticsEngine()
    engine.exec_results = [Result(0, "", "curl exit 28\n")]
    with pytest.raises(AssertionError) as failure:
        make_agent(engine).calls(("GET", "/v1/messages"))
    message = str(failure.value)
    assert "inside agent" in message and "ip neigh" in message and "log line 99" in message, message


def test_a_successful_call_does_not_collect_diagnostics():
    engine = FakeDiagnosticsEngine()
    engine.exec_results = [Result(0, json.dumps({"result": {"ok": True}}) + "\n", "")]
    assert make_agent(engine).mcp("tools/list") == {"result": {"ok": True}}
    assert engine.log_calls == 0 and engine.inspect_calls == []
