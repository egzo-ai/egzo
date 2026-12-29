# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""`egzo message send | ls | reply`, and what a person sees of it in `egzo ps` and `egzo events`.

One project is up for the whole module (the `team` fixture: a template `worker` and two instances, `coder` and `reviewer`).
A spec that counts something (the OPEN and WAITING columns of `ps`) takes fresh agents with `pair`, so that what the other
specs did cannot show in it. What the agents do from inside (the HTTP and MCP tools) is in test_agent_api.py."""

import json
import os
import subprocess
import time

import pytest

from agentapi import Agent, ID
from support import table


def test_a_request_is_sent_listed_fetched_by_its_recipient_only_and_resolved(team):
    coder, reviewer = team.coder, team.reviewer
    first = team.send("coder", "please review the diff")
    others = {first, team.send("coder", "second"), team.send("coder", "third")}
    assert len(others) == 3 and all(ID.match(i) for i in others), "message ids are unguessable and distinct"

    row = team.messages()[first]
    assert (row["FROM"], row["TO"], row["KIND"], row["STATE"]) == ("operator", "agent:coder", "request", "queued")
    assert "please review the diff" in row["TEXT"]

    # Another agent's attempt looks exactly like an unknown id, and fetches nothing.
    foreign = reviewer.call("GET", f"/v1/messages/{first}")
    unknown = reviewer.call("GET", "/v1/messages/m" + "0" * 32)
    assert foreign == unknown and foreign[0] == 404 and "no such message" in json.dumps(foreign[1])
    assert team.messages()[first]["STATE"] == "queued"

    message = coder.get(first)
    assert message["id"] == first and message["from"] == "operator" and message["kind"] == "request"
    assert message["text"] == "please review the diff" and message["time"]
    assert coder.get(first)["text"] == "please review the diff", "fetching again returns it and changes nothing"
    assert team.messages()[first]["STATE"] == "fetched"
    assert [e["type"] for e in team.events_of(first, "message", "fetched")] == ["message", "fetched"]

    # list_messages is what the agent owes: its own fetched items, not the queued ones, not another agent's
    listed = [m["id"] for m in coder.call("GET", "/v1/messages")[1]]
    assert first in listed and not (others - {first}) & set(listed)
    assert first not in json.dumps(reviewer.call("GET", "/v1/messages")[1])
    coder.resolve(first)
    assert first not in json.dumps(coder.call("GET", "/v1/messages")[1])


def test_resolving_closes_a_fetched_request_sends_the_result_back_and_refuses_what_is_not_allowed(team):
    coder, reviewer = team.coder, team.reviewer
    unfetched = team.send("coder", "do it")
    path = f"/v1/messages/{unfetched}/resolve"
    code, text = coder.call("POST", path, {"text": "ok", "outcome": "done"})
    assert code in (400, 409) and "fetch" in json.dumps(text), "an unfetched request cannot be resolved"
    coder.get(unfetched)
    assert coder.call("POST", path, {"text": "ok", "outcome": "perhaps"})[0] == 400
    assert coder.call("POST", path, {"text": "", "outcome": "done"})[0] == 400
    assert reviewer.call("POST", path, {"text": "ok", "outcome": "done"})[0] == 404, "not the reviewer's message"
    assert coder.resolve(unfetched, "all green")[0] in (200, 204)
    code, text = coder.resolve(unfetched)
    assert code in (400, 409) and "resolved" in json.dumps(text), "a resolution is final"

    assert unfetched not in team.messages(), "no longer open"
    assert team.messages("--all")[unfetched]["STATE"] == "resolved"
    reply = next(e for e in team.events_of(unfetched, "message") if e["data"]["kind"] == "resolution")
    assert reply["actor"] == coder.id_address and reply["data"]["to"] == "operator" and reply["text"] == "all green"
    assert next(e for e in team.events_of(unfetched, "resolved"))["data"]["outcome"] == "done"

    for outcome in ("declined", "failed"):
        message_id = team.send("coder", f"{outcome} please")
        coder.get(message_id)
        assert coder.resolve(message_id, "no", outcome)[0] in (200, 204)
        assert next(e for e in team.events_of(message_id, "resolved"))["data"]["outcome"] == outcome


def test_an_agent_asks_a_question_the_operator_answers_and_the_answer_goes_back(pair, team):
    asker, other = pair
    p = team.project
    message_id = team.send(asker.name, "deploy it")
    asker.get(message_id)

    path = f"/v1/messages/{message_id}/update"
    assert other.call("POST", path, {"text": "not mine"})[0] == 404
    code, body = asker.call("POST", path, {"text": "halfway there"})
    assert code in (200, 201) and ID.match(body["id"])
    update = next(e for e in team.events_of(message_id, "message") if e["data"]["kind"] == "update")
    assert update["text"] == "halfway there" and update["data"]["to"] == "operator"
    assert team.messages()[message_id]["STATE"] == "fetched", "an update leaves the request open"

    code, body = asker.call("POST", f"/v1/messages/{message_id}/ask", {"text": "to prod?", "choices": ["yes", "no"]})
    assert code in (200, 201) and ID.match(body["id"])
    question_id = body["id"]
    asked = p.ok("message ls --kind question").stdout
    assert question_id in asked and "to prod?" in asked
    question = team.messages()[question_id]
    assert (question["FROM"], question["TO"], question["KIND"]) == (asker.address, "operator", "question")
    assert team.messages()[message_id]["STATE"] == "fetched", "the request is still open"
    row = next(r for r in table(p.ok("ps").stdout) if r["NAME"] == asker.name)
    assert row["OPEN"] == "1" and row["WAITING"] == "yes"

    p.ok("message reply", question_id, "yes after the tests")
    answer = next(e for e in team.events_of(question_id, "message") if e["data"]["kind"] == "resolution")
    assert answer["data"]["to"] == asker.id_address and answer["actor"] == "operator" and answer["text"] == "yes after the tests"
    assert next(r for r in table(p.ok("ps").stdout) if r["NAME"] == asker.name)["WAITING"] == ""
    assert p.sh("message reply", question_id, "again").returncode != 0, "an answer is final"

    declined = asker.call("POST", f"/v1/messages/{message_id}/ask", {"text": "and the next one?"})[1]["id"]
    p.ok("message reply --outcome declined", declined, "no, skip it")
    assert next(e for e in team.events_of(declined, "resolved"))["data"]["outcome"] == "declined"

    # a reply only closes what was addressed to a person
    refused = p.sh("message reply", message_id, "I did it myself")
    assert refused.returncode != 0 and asker.address in refused.stderr
    assert p.sh("message reply", "m" + "0" * 32, "x").returncode != 0

    # a message to the operator waits until it is answered
    sent = other.send("operator", "I am done with the migration")[1]["id"]
    row = team.messages()[sent]
    assert (row["FROM"], row["TO"], row["STATE"]) == (other.address, "operator", "queued")
    p.ok("message reply", sent, "thanks")
    assert sent not in team.messages()


def test_message_addresses_are_instance_ids_names_resolve_to_the_live_agent_and_a_removed_id_is_refused(pair, team):
    a, b = pair
    code, body = a.send(b.address, "typed as a name")
    assert code in (200, 201), body
    sent = body["id"]
    event = next(e for e in team.events_of(sent, "message") if e["type"] == "message")
    assert (event["actor"], event["agent_id"], event["agent_name"], event["data"]["to"]) == \
        (a.id_address, b.id, b.name, b.id_address), "stored and sent as instance-id addresses, named for display"

    code, body = a.send(b.id_address, "typed as an id")
    assert code in (200, 201), body
    assert next(e for e in team.events_of(body["id"], "message") if e["type"] == "message")["data"]["to"] == b.id_address

    # What an agent reads shows names: the agent of this instance is named, its address typed as a name.
    got = b.get(sent)
    assert (got["from"], got["to"]) == (a.address, b.address)

    # The live agent of a name gets a message typed to that name; the removed instance's id fails clearly.
    name, old_id = b.name, b.id
    team.project.ok("agent rm --force", name)
    code, body = a.send(f"agent:{old_id}", "to the removed one")
    assert code == 404 and "that agent was removed" in json.dumps(body), (code, body)
    later = team.spawn(name=name)
    code, body = a.send(f"agent:{name}", "to the new instance of the name")
    assert code in (200, 201), body
    event = next(e for e in team.events_of(body["id"], "message") if e["type"] == "message")
    assert event["data"]["to"] == later.id_address and later.id != old_id


def test_messages_reach_instances_that_exist_and_only_those(team):
    p, coder = team.project, team.coder

    late = team.spawn()
    sent = team.send(late.name, "hello at once")
    assert team.messages()[sent]["TO"] == late.address, "a spawned instance can be sent a message at once"
    assert coder.send(late.address, "welcome")[0] == 201, "and so can an agent that was there before it"

    refused = p.sh("message send worker hello")
    assert refused.returncode != 0
    assert "worker is a template" in refused.stderr and "egzo agent spawn worker" in refused.stderr
    ghost = p.sh("message send ghost hello")
    assert ghost.returncode != 0 and "ghost" in ghost.stderr

    leaving = team.spawn()
    owed = team.send(leaving.name, "review this")
    p.ok("agent rm --force", leaving.name)
    refused = p.sh("message send", leaving.name, "anyone there?")
    assert refused.returncode != 0 and leaving.name in refused.stderr
    code, body = coder.send(leaving.address, "x")
    assert code in (400, 404, 409) and leaving.name in json.dumps(body), (code, body)
    assert owed in team.messages("--all"), "the record of a removed instance stays"
    assert team.messages("--all")[owed]["STATE"] == "resolved", "removing it fails what it still owed"

    again = team.spawn(leaving.name)
    assert again.call("GET", "/v1/messages")[1] == [], "a new instance of the same name does not inherit the old requests"


def waiting_send(egzo, project, *args):
    return subprocess.Popen(
        [egzo.binary, "message", "send", "--wait", *args], cwd=project.root, env={**os.environ, **project.env},
        stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
    )


def queued(team, text):
    """The id of the message with this text, once `send` has queued it."""
    deadline = time.time() + 30
    while time.time() < deadline:
        found = [e for e in team.events() if e["type"] == "message" and e["text"] == text]
        if found:
            return found[-1]["id"]
        time.sleep(0.3)
    raise AssertionError(f"{text!r} was never queued")


@pytest.mark.parametrize("outcome,code", [("done", 0), ("declined", 3), ("failed", 4)])
def test_send_wait_prints_the_resolution_and_exits_by_outcome(team, egzo, outcome, code):
    text = f"please do it, expecting {outcome}"
    waiter = waiting_send(egzo, team.project, "coder", text)
    message_id = queued(team, text)
    team.coder.get(message_id)
    team.coder.call("POST", f"/v1/messages/{message_id}/update", {"text": "on it"})
    team.coder.resolve(message_id, f"the {outcome} result", outcome)
    out, err = waiter.communicate(timeout=60)
    assert waiter.returncode == code, (out, err)
    assert out.strip() == f"the {outcome} result"
    assert "on it" in err


def test_send_wait_times_out_with_its_own_exit_code_and_leaves_the_message_open(team):
    waited = team.project.sh("message send --wait --timeout 3s coder", "never answered", timeout=60)
    assert waited.returncode == 5, waited.stderr
    assert any("never answered" in row["TEXT"] for row in team.messages().values())


def test_what_an_agent_writes_never_acts_on_the_operators_terminal(pair, team):
    a, b = pair
    p = team.project
    nasty = "working\n\x1b]52;c;ZXZpbA==\x07p-forged-1  forged  running\x1b[2J"
    assert a.call("POST", "/v1/status", {"text": nasty})[0] == 204
    a.send("operator", nasty)
    shown = p.ok("ps").stdout
    assert "\x1b" not in shown and "\x07" not in shown
    containers = json.loads(p.ok("ps --json").stdout)
    assert len(shown.strip().splitlines()) == len(containers) + 1, f"the status forged rows:\n{shown}"
    assert "p-forged-1" not in {row["NAME"] for row in table(shown)}
    listed = p.ok("message ls").stdout
    assert "\x1b" not in listed and "\x07" not in listed

    message_id = team.send(b.name, "do it")
    b.get(message_id)
    b.resolve(message_id, "done \x1b]0;pwned\x07 \x1b[31mred")
    waited = p.sh("message send --wait --timeout 3s", b.name, "again")
    assert "\x1b" not in waited.stdout + waited.stderr


def test_message_ls_filters_by_recipient_sender_kind_and_state(pair, team):
    a, b = pair
    p = team.project

    def ids(result):
        return {row["ID"] for row in table(result.stdout)}

    first, second = team.send(a.name, "for the first"), team.send(b.name, "for the second")
    assert ids(p.ok("message ls --to", a.name)) == {first}
    assert ids(p.ok("message ls --to", b.address)) == {second}
    assert {first, second} <= ids(p.ok("message ls --from operator")) and ids(p.ok("message ls --from", a.name)) == set()
    assert {first, second} <= ids(p.ok("message ls --kind request")) and first not in ids(p.ok("message ls --kind question"))
    assert {first, second} <= ids(p.ok("message ls --state pending")) and first not in ids(p.ok("message ls --state resolved"))

    p.ok("agent rm --force", a.name)  # fails what it still owed
    assert first in ids(p.ok("message ls --state resolved")) and first not in ids(p.ok("message ls --state pending"))
    for flag, value in (("--kind", "rumor"), ("--state", "maybe")):
        refused = p.sh("message ls", flag, value)
        assert refused.returncode != 0 and value in refused.stderr
    assert p.sh("msg send", b.name, "through the alias").returncode == 0, "msg is an alias of message"
    assert p.sh("message reply", "m" + "0" * 32, "x").returncode != 0


def test_an_archived_request_is_kept_listed_for_its_agent_without_a_reply_or_notice(pair, team):
    a, b = pair
    code, sent = a.send("operator", "need approval", subject="Approve")
    assert code in (200, 201), sent
    message_id = sent["id"]
    sidecar = team.container("control").name
    done = subprocess.run(
        team.engine.command("exec", "-i", sidecar, "/egzo", "control", "request", "POST", f"/v1/messages/{message_id}/archive"),
        input=json.dumps({"actor": "operator"}),
        text=True,
        capture_output=True,
        env={**os.environ, **team.engine.env},
    )
    assert done.returncode == 0, done.stderr
    assert team.events_of(message_id, "resolved") == [], "archiving sends no resolution"
    assert not [e for e in team.events_of(message_id, "message") if e.get("data", {}).get("kind") == "resolution"], "no reply is sent"
    assert [e["type"] for e in team.events_of(message_id, "archived")] == ["archived"], "archiving is one event"

    listed = {item["id"]: item for item in a.call("GET", "/v1/messages?sent=1")[1]}
    assert listed[message_id]["archived"] is True and listed[message_id]["state"] == "queued", "the agent still sees it, archived"
    sent_mcp = {item["id"]: item for item in a.tool("list_messages")["structuredContent"]["sent"]}
    assert sent_mcp[message_id]["archived"] is True, "list_messages shows it archived"

    assert message_id not in team.messages(), "an archived message is not pending"
    assert message_id not in team.messages("--all", "--state", "pending"), "pending excludes archived"
    assert message_id in team.messages("--state", "archived"), "message ls --state archived finds it"
    assert team.messages("--all")[message_id]["STATE"] == "archived", "message ls --all says it is archived"
