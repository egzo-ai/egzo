# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""EXPERIMENT for #467, not for main: restart control under an agent that talks to it, many times, and record control's MAC
on the agent's network and the agent's neighbour entry before and after, and whether the first call after the restart connects."""

import time

import pytest

from agentapi import Agent
from support import custom, spec

ROUNDS = 12
CALL = ('curl -sS -o /dev/null -w "%{http_code} %{time_total}" -m 10 -u "$EGZO_AGENT:$EGZO_TOKEN" -X POST "$EGZO_CONTROL_URL/mcp" '
        "-H 'content-type: application/json' -H 'accept: application/json, text/event-stream' "
        """-d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}'""")


@pytest.mark.smoke
def test_467_probe(shared_project, engine, egzo):
    shared_project.up(spec(agents={"worker": custom(engine.session_image(egzo.binary))}))
    control = f"{shared_project.name}-control-1"
    a = Agent(engine, shared_project, shared_project.spawn("worker", "probe"))
    network = next(iter(engine.inspect(a.container.name)["NetworkSettings"]["Networks"]))

    def mac():
        return engine.inspect(control)["NetworkSettings"]["Networks"].get(network, {}).get("MacAddress")

    def neigh():
        return " | ".join(line for line in a.exec("cat /proc/net/arp").stdout.splitlines()[1:])

    rows, failed = [], 0
    for n in range(ROUNDS):
        warm = a.exec(CALL)
        before, arp_before = mac(), neigh()
        shared_project.ok("restart control")
        started = time.monotonic()
        after_call = a.exec(CALL)
        took = time.monotonic() - started
        after, arp_after = mac(), neigh()
        ok = after_call.returncode == 0
        failed += not ok
        rows.append(f"round {n}: warm={warm.stdout!r} mac {before} -> {after} ({'same' if before == after else 'CHANGED'}); "
                    f"call after restart rc={after_call.returncode} {after_call.stdout!r} {after_call.stderr.strip()!r} in {took:.1f}s\n"
                    f"    arp before: {arp_before}\n    arp after:  {arp_after}")
    pytest.fail(f"#467 probe on {engine.name if hasattr(engine, 'name') else engine}: {failed}/{ROUNDS} calls failed after a restart\n" + "\n".join(rows))
