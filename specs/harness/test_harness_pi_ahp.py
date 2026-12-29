# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""pi in AHP mode, end to end, with the real TUI and a scripted model (fixtures/claude_ahp_stub.mjs) inside the instance.

pi has no AHP server of its own: egzo's harness-agnostic AHP helper runs next to pi, and egzo's pi extension (internal/pimod) maps
pi's session events to the helper's normalized protocol and turns its commands into pi.sendUserMessage and ctx.abort()."""

import json
import os
import queue
import re
import shlex
import subprocess
import threading
import time
from pathlib import Path

import pexpect
import pytest

from hubkit import eventually
from support import agent, spec

FIXTURES = Path(__file__).parent.parent / "fixtures"
STUB_PORT = 8126
STUB_LOG = "/tmp/pi-ahp-stub.log"
API_KEY = "sk-ant-egzo-spec-not-a-real-key-0000000000"
NAME = "pi-chat"
INIT = {"channel": "ahp-root://", "clientId": "egzo-spec", "protocolVersions": ["1.0.0"], "initialSubscriptions": ["ahp-root://"]}
STORY = "Once upon a time, a small agent lived in a container. It streamed its answers, word by word, to a hub far away. The end."


def in_instance(engine, project, command):
    return engine.exec(engine.instance(project.name, NAME).name, "sh", "-c", command)


def start_stub(engine, project):
    container = engine.instance(project.name, NAME).name
    copied = engine.put_file(container, FIXTURES / "claude_ahp_stub.mjs", "/tmp/claude_ahp_stub.mjs")
    assert copied.returncode == 0, copied.stderr
    engine.exec(container, "node", "/tmp/claude_ahp_stub.mjs", str(STUB_PORT), STUB_LOG, detach=True)
    assert eventually(lambda: "listening" in in_instance(engine, project, f"cat {STUB_LOG} 2>/dev/null").stdout, seconds=20), \
        "the scripted model listens"


def point_pi_at_stub(engine, project):
    script = (
        "const fs=require('fs'),path=require('path');const dir=process.env.HOME+'/.pi/agent';fs.mkdirSync(dir,{recursive:true});"
        "const p=path.join(dir,'models.json');let c={};try{c=JSON.parse(fs.readFileSync(p))}catch{};"
        "c.providers={...(c.providers||{}),anthropic:{...(c.providers?.anthropic||{}),baseUrl:process.argv[1]}};"
        "fs.writeFileSync(p,JSON.stringify(c,null,2))"
    )
    done = in_instance(engine, project, f"node -e {shlex.quote(script)} {shlex.quote(f'http://127.0.0.1:{STUB_PORT}/v1')}")
    assert done.returncode == 0, done.stderr


def model_requests(engine, project):
    rows = [json.loads(line) for line in in_instance(engine, project, f"cat {STUB_LOG} 2>/dev/null").stdout.splitlines() if line.strip()]
    return [row for row in rows if "listening" not in row]


class Chat:
    """A client of the agent's AHP server, as the hub is one: `egzo agent ahp` in the instance, kept open."""

    def __init__(self, engine, project):
        container = engine.instance(project.name, NAME).name
        self.process = subprocess.Popen(engine.command("exec", "-i", container, "egzo", "agent", "ahp"), env={**os.environ, **engine.env},
                                        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, bufsize=1)
        self.got = queue.Queue()
        self.seen = []
        self.claimed = set()
        self.next_id = 0
        self.seq = 0
        threading.Thread(target=self._read, daemon=True).start()
        answer = self.ask("initialize", INIT)
        assert answer.get("result"), f"the adapter answers initialize: {answer}"
        note = self.wait(lambda m: m.get("method") == "x-egzo/mainSession", 30, "the main session")
        self.session, self.chat = note["params"]["session"], note["params"]["chat"]
        self.ask("subscribe", {"channel": self.chat})

    def _read(self):
        for line in self.process.stdout:
            try:
                message = json.loads(line)
            except ValueError:
                continue
            message["_at"] = time.time()
            self.seen.append(message)
            self.got.put(message)

    def send(self, message):
        self.process.stdin.write(json.dumps(message) + "\n")
        self.process.stdin.flush()

    def ask(self, method, params):
        self.next_id += 1
        asked = self.next_id
        self.send({"jsonrpc": "2.0", "id": asked, "method": method, "params": params})
        return self.wait(lambda m: m.get("id") == asked, 30, method)

    def wait(self, check, seconds, what):
        deadline = time.time() + seconds
        while time.time() < deadline:
            for i, message in enumerate(list(self.seen)):
                if i not in self.claimed and check(message):
                    self.claimed.add(i)
                    return message
            try:
                self.got.get(timeout=0.5)
            except queue.Empty:
                pass
        pytest.fail(f"timed out waiting for {what}; the last actions: {[a['type'] for a in self.actions()][-30:]}")

    def dispatch(self, action):
        self.seq += 1
        self.send({"jsonrpc": "2.0", "method": "dispatchAction", "params": {"channel": self.chat, "clientSeq": self.seq, "action": action}})

    def action(self, kind, seconds=60, **match):
        def check(m):
            if m.get("method") != "action":
                return False
            a = m["params"]["action"]
            return a.get("type") == kind and all(a.get(k) == v for k, v in match.items())
        return self.wait(check, seconds, f"{kind} {match}")["params"]

    def actions(self, turn=None):
        found = [m["params"]["action"] | {"_at": m["_at"], "_rejected": m["params"].get("rejectionReason")}
                 for m in self.seen if m.get("method") == "action"]
        return [a for a in found if turn is None or a.get("turnId") == turn]

    def prompt(self, text):
        turn = f"spec-{time.time_ns()}"
        self.dispatch({"type": "chat/turnStarted", "turnId": turn, "message": {"text": text, "origin": {"kind": "user"}}})
        started = self.action("chat/turnStarted", turnId=turn)
        assert not started.get("rejectionReason"), started
        return turn

    def state(self):
        return self.ask("subscribe", {"channel": self.chat})["result"]["snapshot"]["state"]

    def session_state(self):
        return self.ask("subscribe", {"channel": self.session})["result"]["snapshot"]["state"]

    def runs_unasked(self, turn):
        """Waits for a tool call to be ready, as pi runs it: with no confirmation, since pi has no approval prompts."""
        ready = self.action("chat/toolCallReady", 60, turnId=turn)["action"]
        assert ready.get("confirmed") == "not-needed" and not ready.get("confirmationTitle"), ready
        return ready

    def said(self, turn):
        out = ""
        for a in self.actions(turn):
            if a["type"] == "chat/responsePart" and a["part"].get("kind") == "markdown":
                out += a["part"].get("content", "")
            elif a["type"] == "chat/delta":
                out += a["content"]
        return out

    def close(self):
        self.process.terminate()


@pytest.fixture(scope="module")
def pi(shared_project, engine, egzo):
    p = shared_project
    p.env.update({"ANTHROPIC_API_KEY": API_KEY})
    img = engine.harness_image("pi", egzo.binary)
    p.up(
        spec(
            providers={"anthropic": {"type": "anthropic", "credential": "env/ANTHROPIC_API_KEY"}},
            egress={"default": {"allow": ["platform.claude.com"]}},
            agents={"pi": agent(harness="pi", image=img, provider="anthropic", model="claude-sonnet-5-5", inject={"human_quiet": "1s"})},
        ),
        timeout=900,
    )
    p.ok("agent spawn", "pi", NAME, "--ahp", timeout=900)
    point_pi_at_stub(engine, p)
    p.ok("agent stop", NAME, timeout=300)
    p.ok("agent start", NAME, timeout=300)
    start_stub(engine, p)
    return p


@pytest.fixture
def chat(pi, engine):
    client = eventually(lambda: _connect(engine, pi), seconds=120)
    assert client, "egzo agent ahp reaches pi's extension and helper"
    yield client
    client.close()


def _connect(engine, project):
    try:
        client = Chat(engine, project)
        # wait until the extension has sent ready
        deadline = time.time() + 20
        while time.time() < deadline:
            if client.session_state().get("provider") == "pi":
                return client
            time.sleep(0.5)
        client.close()
        return None
    except BaseException:  # noqa: BLE001 - the adapter is not up yet: try again
        return None


def test_the_answer_streams_to_the_chat_as_the_model_writes_it(chat):
    turn = chat.prompt("tell me a story")
    chat.action("chat/turnComplete", 120, turnId=turn)
    actions = chat.actions(turn)
    kinds = [a["type"] for a in actions]
    deltas = [a for a in actions if a["type"] == "chat/delta"]
    assert "chat/reasoning" in kinds or any(a["type"] == "chat/responsePart" and a["part"].get("kind") == "reasoning" for a in actions), \
        f"the thinking is in the chat: {kinds}"
    assert len(deltas) >= 5, f"the answer comes in pieces: {kinds}"
    assert chat.said(turn) == STORY, "the pieces make the whole answer"
    first, done = deltas[0]["_at"], next(a for a in actions if a["type"] == "chat/turnComplete")["_at"]
    assert done - first > 1.0, f"the first piece came {done - first:.2f}s before the end"
    final = chat.state()["turns"][-1]
    assert final["id"] == turn and final["state"] == "complete"
    assert any(p["kind"] == "markdown" and p["content"] == STORY for p in final["responseParts"])
    assert final.get("usage", {}).get("outputTokens")


def test_a_tool_call_runs_without_asking_and_shows_its_result(chat, pi, engine):
    in_instance(engine, pi, "rm -f /tmp/ran-by-the-model")
    turn = chat.prompt("run a command")
    chat.action("chat/toolCallStart", 60, turnId=turn)
    chat.action("chat/toolCallDelta", 60, turnId=turn)
    ready = chat.runs_unasked(turn)
    assert ready["toolInput"], ready
    chat.action("chat/turnComplete", 120, turnId=turn)
    assert in_instance(engine, pi, "test -e /tmp/ran-by-the-model").returncode == 0, "the shell command ran"
    assert "Tool said: ran" in chat.said(turn), chat.said(turn)


def test_steering_reaches_the_model_during_the_turn_and_a_queued_message_runs_after_it(chat, pi, engine):
    turn = chat.prompt("slow work")
    chat.action("chat/toolCallStart", 60, turnId=turn)
    chat.runs_unasked(turn)
    assert eventually(lambda: in_instance(engine, pi, "pgrep -f '^sleep 6'").returncode == 0, seconds=30), "the command runs"
    # a second prompt while the turn runs is refused: follow-ups are pending messages
    busy = f"spec-busy-{time.time_ns()}"
    chat.dispatch({"type": "chat/turnStarted", "turnId": busy, "message": {"text": "hello", "origin": {"kind": "user"}}})
    assert chat.action("chat/turnStarted", turnId=busy).get("rejectionReason")
    chat.dispatch({"type": "chat/pendingMessageSet", "kind": "steering", "id": "steer-1", "message": {"text": "also mention cats", "origin": {"kind": "user"}}})
    chat.action("chat/pendingMessageSet", id="steer-1")
    chat.dispatch({"type": "chat/pendingMessageSet", "kind": "queued", "id": "queued-1", "message": {"text": "hello after", "origin": {"kind": "user"}}})
    chat.action("chat/pendingMessageSet", id="queued-1")
    chat.action("chat/pendingMessageRemoved", 60, id="steer-1")
    chat.action("chat/turnComplete", 120, turnId=turn)
    assert any("also mention cats" in json.dumps(r) for r in model_requests(engine, pi)), \
        "pi gave the model the steering message during the turn: " + json.dumps(model_requests(engine, pi))
    after = chat.action("chat/turnStarted", 120, queuedMessageId="queued-1")
    assert after["action"]["message"]["text"] == "hello after"
    chat.action("chat/turnComplete", 120, turnId=after["action"]["turnId"])


def test_the_chat_can_stop_a_turn_and_its_tools(chat, pi, engine):
    turn = chat.prompt("slow work")
    chat.action("chat/toolCallStart", 60, turnId=turn)
    chat.runs_unasked(turn)
    assert eventually(lambda: in_instance(engine, pi, "pgrep -f '^sleep 6'").returncode == 0, seconds=30), "the command runs"
    chat.dispatch({"type": "chat/turnCancelled", "turnId": turn})
    chat.action("chat/turnCancelled", 30, turnId=turn)
    assert eventually(lambda: in_instance(engine, pi, "pgrep -f '^sleep 6'").returncode != 0, seconds=20), "its command is stopped too"


def test_a_call_a_codemode_script_makes_is_shown_in_the_turn_as_the_scripts_own(chat, pi, engine):
    """pi's nested tool calls (a codemode script calling bash) carry the call that made them: the chat shows them in the turn, under the
    codemode call, as AHP has it for work done within a turn by something other than the main loop."""
    in_instance(engine, pi, "rm -f /tmp/made-by-codemode")
    turn = chat.prompt("use codemode")

    def nested(m):
        a = m.get("params", {}).get("action", {}) if m.get("method") == "action" else {}
        return a.get("type") == "chat/toolCallStart" and a.get("turnId") == turn and (a.get("_meta") or {}).get("subagent")

    call = chat.wait(nested, 120, "the script's own bash call")["params"]["action"]
    script = next(a for a in chat.actions(turn) if a["type"] == "chat/toolCallStart" and "codemode" in a.get("toolName", ""))
    assert call["_meta"]["subagent"]["toolCallId"] == script["toolCallId"], f"the nested call names the codemode call: {call}"
    assert call["toolCallId"].startswith(script["toolCallId"] + "/"), call
    chat.action("chat/turnComplete", 120, turnId=turn)
    assert in_instance(engine, pi, "test -e /tmp/made-by-codemode").returncode == 0, "the script's bash call ran"
    assert "nested" in chat.said(turn), chat.said(turn)


def screen(terminal, until, seconds=30):
    """What the attached TUI draws, escape sequences taken out, until a pattern shows or the time is up."""
    shown = b""
    deadline = time.time() + seconds
    while time.time() < deadline and not re.search(until, re.sub(rb"\x1b\[[0-9;?<>=]*[A-Za-z~]|\x1b.", b"", shown)):
        try:
            shown += terminal.read_nonblocking(65536, timeout=1)
        except pexpect.TIMEOUT:
            pass
        except pexpect.EOF:
            break
    return re.sub(rb"\x1b\[[0-9;?<>=]*[A-Za-z~]|\x1b.", b"", shown).decode("utf-8", "replace")


def test_a_session_the_person_opens_in_the_terminal_is_not_the_chats(chat, pi, engine):
    """The chat is the main session's. /new in the TUI opens another one, which works but is not shown: its turn does not reach the chat.
    A restart brings pi back to the main session, and the chat goes on there."""
    turns = len(chat.state()["turns"])
    asked = len(model_requests(engine, pi))
    seen = len(chat.seen)
    terminal = pi.pty("agent attach", NAME, dimensions=(40, 140), timeout=60)
    try:
        screen(terminal, rb"ctrl\+o more|\(auto\)", 30)
        terminal.send("/new")
        time.sleep(1)
        terminal.send("\r")
        time.sleep(3)
        terminal.send("\x1b[200~tell me a story\x1b[201~")
        time.sleep(0.5)
        terminal.send("\r")
        assert eventually(lambda: any(r["prompt"] == "tell me a story" for r in model_requests(engine, pi)[asked:]), seconds=60), \
            "pi ran the turn typed in the new session: " + json.dumps(model_requests(engine, pi)[asked:])
        time.sleep(5)  # its answer streams, a moment apart
    finally:
        terminal.send(b"\x1d")
        terminal.expect(pexpect.EOF)
    started = [m["params"]["action"] for m in chat.seen[seen:]
               if m.get("method") == "action" and m["params"]["action"].get("type") == "chat/turnStarted"]
    assert not started and len(chat.state()["turns"]) == turns, f"the other session's turn is not in the chat: {started}"
    chat.close()
    pi.ok("agent stop", NAME, timeout=300)
    pi.ok("agent start", NAME, timeout=300)
    start_stub(engine, pi)
    again = eventually(lambda: _connect(engine, pi), seconds=120)
    assert again, "the helper is back"
    try:
        assert again.session_state().get("provider") == "pi"
        turn = again.prompt("tell me a story")
        again.action("chat/turnComplete", 120, turnId=turn)
        assert again.said(turn) == STORY, "the chat goes on in the main session after the restart"
    finally:
        again.close()


def test_a_restart_keeps_the_main_session_and_its_chat(chat, pi, engine):
    before = [t["message"]["text"] for t in chat.state()["turns"]]
    assert before, "the specs before had turns"
    chat.close()
    pi.ok("agent stop", NAME, timeout=300)
    pi.ok("agent start", NAME, timeout=300)
    start_stub(engine, pi)
    again = eventually(lambda: _connect(engine, pi), seconds=120)
    assert again, "the helper is back"
    try:
        after = [t["message"]["text"] for t in again.state()["turns"]]
        assert after[:len(before)] == before, "the chat has its turns, restored from the helper's state file"
        turn = again.prompt("tell me a story")
        again.action("chat/turnComplete", 120, turnId=turn)
        assert again.said(turn) == STORY, "and goes on, streaming, in the resumed session"
    finally:
        again.close()
