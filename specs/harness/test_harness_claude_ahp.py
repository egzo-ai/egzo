# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Claude Code in AHP mode, end to end, with the real TUI: everything the hub's chat does with a Claude Code agent, against a scripted
model (fixtures/claude_ahp_stub.mjs) that streams its answers in pieces, inside the instance, on its own localhost.

Claude Code's AHP helper reaches into Claude Code through egzo's mod (internal/claudeahp/mod), a plugin its TUI loads: the answer as it
streams, the turns, the prompts, the tool calls, the subagents and Claude Code's PermissionRequest; and the hub's prompts go into the TUI's
own prompt box. That API is not a stable contract of Claude Code's yet, so these specs are how a new Claude Code release is judged: they run
with the version harness/claude-code/Dockerfile pins, and with any other one (EGZO_SPEC_CLAUDE_CODE_VERSION, which the nightly canary sets
to the latest release). Each spec is one thing the chat does; together they are all of it.

The client is the hub's own bridge, `egzo agent ahp`, run in the instance and kept open (the link's filter, which sits between the two on the
hub's side, has specs of its own in test_harness_ahp.py). The agent asks for approvals (its settings: set Claude Code's
permissions.defaultMode to default), so they can be given in the chat."""

import json
import os
import queue
import re
import subprocess
import threading
import time
from pathlib import Path

import pexpect
import pytest

from hubkit import eventually
from support import agent, spec, table

FIXTURES = Path(__file__).parent.parent / "fixtures"
STUB_PORT = 8125
STUB_LOG = "/tmp/claude-ahp-stub.log"
API_KEY = "sk-ant-egzo-spec-not-a-real-key-0000000000"
NAME = "cc-chat"
INIT = {"channel": "ahp-root://", "clientId": "egzo-spec", "protocolVersions": ["1.0.0"], "initialSubscriptions": ["ahp-root://"]}
STORY = "Once upon a time, a small agent lived in a container. It streamed its answers, word by word, to a hub far away. The end."


def in_instance(engine, project, command):
    return engine.exec(engine.instance(project.name, NAME).name, "sh", "-c", command)


def activity(project):
    """The agent's activity, as `egzo ps` says it."""
    return next((row["ACTIVITY"] for row in table(project.ok("ps").stdout) if row["NAME"] == NAME), None)


def start_stub(engine, project):
    container = engine.instance(project.name, NAME).name
    copied = engine.put_file(container, FIXTURES / "claude_ahp_stub.mjs", "/tmp/claude_ahp_stub.mjs")
    assert copied.returncode == 0, copied.stderr
    engine.exec(container, "node", "/tmp/claude_ahp_stub.mjs", str(STUB_PORT), STUB_LOG, detach=True)
    assert eventually(lambda: "listening" in in_instance(engine, project, f"cat {STUB_LOG} 2>/dev/null").stdout, seconds=20), \
        "the scripted model listens"


def model_requests(engine, project):
    """What the scripted model was asked, in order."""
    rows = [json.loads(line) for line in in_instance(engine, project, f"cat {STUB_LOG} 2>/dev/null").stdout.splitlines() if line.strip()]
    return [row for row in rows if "listening" not in row]


class Chat:
    """A client of the agent's AHP server, as the hub is one: `egzo agent ahp` in the instance, kept open. Every message it gets is kept,
    with when it came."""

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
        assert answer.get("result"), f"the helper answers initialize: {answer} {self.process.stderr.read() if self.process.poll() is not None else ''}"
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
        """The first message, in the order they came, that check takes and no wait returned yet: what came while waiting for something else
        is not lost."""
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
        """The next action of that type (and those fields) the server sends; its envelope's params."""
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
        """Starts a turn with a prompt, as the hub does; its id."""
        turn = f"spec-{time.time_ns()}"
        self.dispatch({"type": "chat/turnStarted", "turnId": turn, "message": {"text": text, "origin": {"kind": "user"}}})
        started = self.action("chat/turnStarted", turnId=turn)
        assert not started.get("rejectionReason"), started
        return turn

    def state(self):
        return self.ask("subscribe", {"channel": self.chat})["result"]["snapshot"]["state"]

    def idle(self, seconds=120):
        if eventually(lambda: self.state().get("activeTurn") is None, seconds=seconds):
            return
        active = self.state().get("activeTurn") or {}
        parts = [(p["kind"], (p.get("toolCall") or {}).get("displayName"), (p.get("toolCall") or {}).get("status")) for p in active.get("responseParts", [])]
        log = [(a["type"], a.get("turnId", "")[-6:], a.get("toolCallId", "")[-6:], a.get("displayName") or a.get("confirmationTitle") or "",
                a.get("_rejected") or "") for a in self.actions()]
        pytest.fail(f"the chat is not idle: {active.get('message', {}).get('text')!r} {parts}\nwhat the chat got: {log}")

    def said(self, turn):
        """The text the turn's answer streamed, put together from its parts and the deltas."""
        out = ""
        for a in self.actions(turn):
            if a["type"] == "chat/responsePart" and a["part"].get("kind") == "markdown":
                out += a["part"].get("content", "")
            elif a["type"] == "chat/delta":
                out += a["content"]
        return out

    def close(self):
        self.process.terminate()


def document(image, **env):
    return spec(
        providers={"anthropic": {"type": "anthropic", "credential": "env/ANTHROPIC_API_KEY"}},
        egress={"default": {"allow": ["platform.claude.com"]}},
        agents={"cc": agent(harness="claude-code", image=image, provider="anthropic", settings={"permissions": {"defaultMode": "default"}},
                            env={"ANTHROPIC_BASE_URL": f"http://127.0.0.1:{STUB_PORT}", **env}, inject={"human_quiet": "1s"})},
    )


@pytest.fixture(scope="module")
def claude(shared_project, engine, egzo):
    p = shared_project
    p.env.update({"ANTHROPIC_API_KEY": API_KEY})
    p.cc = engine.harness_image("claude-code", egzo.binary)
    p.up(document(p.cc), timeout=900)
    p.ok("agent spawn", "cc", NAME, "--ahp", timeout=900)
    start_stub(engine, p)
    return p


@pytest.fixture
def chat(claude, engine):
    client = eventually(lambda: _connect(engine, claude), seconds=120)
    assert client, "egzo agent ahp reaches Claude Code's AHP helper"
    client.idle()
    yield client
    client.close()


def _connect(engine, project):
    try:
        return Chat(engine, project)
    except BaseException:  # noqa: BLE001 - the helper is not up yet: try again
        return None


def test_the_answer_streams_to_the_chat_as_the_model_writes_it(chat):
    turn = chat.prompt("tell me a story")
    chat.action("chat/turnComplete", 120, turnId=turn)
    actions = chat.actions(turn)
    kinds = [a["type"] for a in actions]
    deltas = [a for a in actions if a["type"] == "chat/delta"]
    assert "chat/reasoning" in kinds or any(a["type"] == "chat/responsePart" and a["part"].get("kind") == "reasoning" for a in actions), \
        f"the thinking is in the chat: {kinds}"
    assert len(deltas) >= 5, f"the answer comes in pieces, as it streams: {kinds}"
    assert chat.said(turn) == STORY, "the pieces make the whole answer"
    # the pieces came as the model wrote them (a piece every 150 ms), not all at once when the turn ended
    first, done = deltas[0]["_at"], next(a for a in actions if a["type"] == "chat/turnComplete")["_at"]
    assert done - first > 1.0, f"the first piece came {done - first:.2f}s before the end of the turn"
    final = chat.state()["turns"][-1]
    assert final["id"] == turn and final["state"] == "complete"
    assert any(p["kind"] == "markdown" and p["content"] == STORY for p in final["responseParts"]), "the chat keeps the whole answer"
    assert final.get("usage", {}).get("outputTokens"), "and what it cost"


def test_a_tool_call_streams_its_arguments_and_waits_for_an_approval_in_the_chat(chat, claude, engine):
    in_instance(engine, claude, "rm -f /tmp/ran-by-the-model")
    turn = chat.prompt("run a command")
    chat.action("chat/toolCallStart", turnId=turn)
    chat.action("chat/toolCallDelta", turnId=turn)
    waiting = chat.wait(lambda m: m.get("method") == "action" and m["params"]["action"].get("type") == "chat/toolCallReady"
                        and m["params"]["action"].get("turnId") == turn and m["params"]["action"].get("confirmationTitle"), 60, "the approval")
    ready = waiting["params"]["action"]
    assert "touch /tmp/ran-by-the-model" in ready["toolInput"], ready
    assert chat.state()["status"] == 24, "the chat waits for the person"
    assert in_instance(engine, claude, "test -e /tmp/ran-by-the-model").returncode != 0, "nothing ran before the approval"
    chat.dispatch({"type": "chat/toolCallConfirmed", "turnId": turn, "toolCallId": ready["toolCallId"], "approved": True, "confirmed": "user-action"})
    done = chat.action("chat/toolCallComplete", 60, turnId=turn)
    assert done["action"]["result"]["success"], done
    chat.action("chat/turnComplete", 60, turnId=turn)
    assert in_instance(engine, claude, "test -e /tmp/ran-by-the-model").returncode == 0, "the approved command ran"
    assert "Tool said: ran" in chat.said(turn)


def test_a_tool_call_denied_in_the_chat_does_not_run(chat, claude, engine):
    in_instance(engine, claude, "rm -f /tmp/ran-by-the-model")
    turn = chat.prompt("run a command")
    waiting = chat.wait(lambda m: m.get("method") == "action" and m["params"]["action"].get("type") == "chat/toolCallReady"
                        and m["params"]["action"].get("turnId") == turn and m["params"]["action"].get("confirmationTitle"), 60, "the approval")
    call = waiting["params"]["action"]["toolCallId"]
    chat.dispatch({"type": "chat/toolCallConfirmed", "turnId": turn, "toolCallId": call, "approved": False, "reason": "denied",
                   "reasonMessage": "not in this spec"})
    chat.action("chat/turnComplete", 60, turnId=turn)
    assert in_instance(engine, claude, "test -e /tmp/ran-by-the-model").returncode != 0, "a denied command does not run"
    assert any("not in this spec" in "".join(r["results"]) for r in model_requests(engine, claude)), "the model is told why"


def test_a_question_is_answered_in_the_chat(chat, claude, engine):
    turn = chat.prompt("ask me")
    request = chat.action("chat/inputRequested", 60, turnId=turn)["action"]["request"]
    question = request["questions"][0]
    assert question["message"] == "Which color do you like?" and [o["label"] for o in question["options"]] == ["Red", "Blue"], request
    blue = next(o["id"] for o in question["options"] if o["label"] == "Blue")
    assert eventually(lambda: activity(claude) == "blocked", seconds=30), f"the agent is blocked while its question waits: {activity(claude)}"
    chat.dispatch({"type": "chat/inputCompleted", "requestId": request["id"], "response": "accept",
                   "answers": {question["id"]: {"state": "submitted", "value": {"kind": "selected", "value": blue}}}})
    chat.action("chat/turnComplete", 60, turnId=turn)
    assert '"Which color do you like?"="Blue"' in chat.said(turn), "Claude Code got the answer: " + chat.said(turn)
    assert eventually(lambda: activity(claude) != "blocked", seconds=30), "and no longer blocked once it is answered"


def test_steering_reaches_the_model_during_the_turn_and_a_queued_message_runs_after_it(chat, claude, engine):
    turn = chat.prompt("slow work")
    chat.action("chat/toolCallStart", 60, turnId=turn)
    waiting = chat.wait(lambda m: m.get("method") == "action" and m["params"]["action"].get("type") == "chat/toolCallReady"
                        and m["params"]["action"].get("turnId") == turn and m["params"]["action"].get("confirmationTitle"), 60, "the approval")
    chat.dispatch({"type": "chat/toolCallConfirmed", "turnId": turn, "toolCallId": waiting["params"]["action"]["toolCallId"], "approved": True,
                   "confirmed": "user-action"})
    chat.action("chat/toolCallConfirmed", turnId=turn)
    # a second prompt while the turn runs is refused: follow-ups are pending messages
    busy = f"spec-busy-{time.time_ns()}"
    chat.dispatch({"type": "chat/turnStarted", "turnId": busy, "message": {"text": "hello", "origin": {"kind": "user"}}})
    assert chat.action("chat/turnStarted", turnId=busy).get("rejectionReason")
    chat.dispatch({"type": "chat/pendingMessageSet", "kind": "steering", "id": "steer-1", "message": {"text": "also mention cats", "origin": {"kind": "user"}}})
    chat.action("chat/pendingMessageSet", id="steer-1")
    chat.dispatch({"type": "chat/pendingMessageSet", "kind": "queued", "id": "queued-1", "message": {"text": "hello after", "origin": {"kind": "user"}}})
    chat.action("chat/pendingMessageSet", id="queued-1")
    # the second sleep waits for its approval too
    second = chat.wait(lambda m: m.get("method") == "action" and m["params"]["action"].get("type") == "chat/toolCallReady"
                       and m["params"]["action"].get("turnId") == turn and m["params"]["action"].get("confirmationTitle")
                       and m["params"]["action"]["toolCallId"] != waiting["params"]["action"]["toolCallId"], 60, "the second approval")
    chat.dispatch({"type": "chat/toolCallConfirmed", "turnId": turn, "toolCallId": second["params"]["action"]["toolCallId"], "approved": True,
                   "confirmed": "user-action"})
    chat.action("chat/pendingMessageRemoved", 60, id="steer-1")
    chat.action("chat/turnComplete", 60, turnId=turn)
    steered = [r for r in model_requests(engine, claude) if any("also mention cats" in s for s in r["steering"])]
    assert steered, "Claude Code gave the model the steering message during the turn"
    after = chat.action("chat/turnStarted", 60, queuedMessageId="queued-1")
    assert after["action"]["message"]["text"] == "hello after"
    chat.action("chat/turnComplete", 60, turnId=after["action"]["turnId"])


def test_the_chat_can_stop_a_turn_and_its_tools(chat, claude, engine):
    turn = chat.prompt("slow work")
    waiting = chat.wait(lambda m: m.get("method") == "action" and m["params"]["action"].get("type") == "chat/toolCallReady"
                        and m["params"]["action"].get("turnId") == turn and m["params"]["action"].get("confirmationTitle"), 60, "the approval")
    chat.dispatch({"type": "chat/toolCallConfirmed", "turnId": turn, "toolCallId": waiting["params"]["action"]["toolCallId"], "approved": True,
                   "confirmed": "user-action"})
    assert eventually(lambda: in_instance(engine, claude, "pgrep -f '^sleep 6'").returncode == 0, seconds=30), "the command runs"
    chat.dispatch({"type": "chat/turnCancelled", "turnId": turn})
    chat.action("chat/turnCancelled", 30, turnId=turn)
    assert eventually(lambda: in_instance(engine, claude, "pgrep -f '^sleep 6'").returncode != 0, seconds=15), "its command is stopped too"


def tui_text(project, seconds=6):
    client = project.pty("agent attach --read-only", NAME, dimensions=(40, 140), timeout=60)
    shown = b""
    deadline = time.time() + seconds
    try:
        while time.time() < deadline:
            shown += client.read_nonblocking(65536, timeout=1)
    except (pexpect.TIMEOUT, pexpect.EOF):
        pass
    client.send(b"\x1d")
    client.expect(pexpect.EOF)
    text = re.sub(rb"\x1b\[[0-9;?<>=]*[A-Za-z~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b.", b" ", shown).decode("utf-8", "replace")
    return re.sub(r"\s+", " ", text)


def test_what_the_chat_sends_shows_in_the_terminal_as_typed(chat, claude):
    turn = chat.prompt("hello from the hub")
    chat.action("chat/turnComplete", 60, turnId=turn)
    shown = tui_text(claude)
    assert "hello from the hub" in shown, "the prompt is in the TUI"
    assert "Prompt from" not in shown, "as the person's own, with no plugin's label: " + shown[-2000:]


def test_a_prompt_typed_in_the_terminal_is_a_turn_of_the_chat_and_streams_there(chat, claude):
    terminal = claude.pty("agent attach", NAME, dimensions=(40, 140), timeout=60)
    time.sleep(3)
    terminal.send("\x1b[200~tell me a story\x1b[201~")
    time.sleep(0.5)
    terminal.send("\r")
    started = chat.action("chat/turnStarted", 60)
    turn = started["action"]["turnId"]
    assert started["action"]["message"]["text"] == "tell me a story"
    chat.action("chat/turnComplete", 120, turnId=turn)
    assert chat.said(turn) == STORY
    terminal.send(b"\x1d")
    terminal.expect(pexpect.EOF)


def test_a_subagents_tool_calls_are_in_the_turn_and_wait_for_approvals_in_the_chat(chat, claude, engine):
    in_instance(engine, claude, "rm -f /tmp/made-by-the-subagent")
    turn = chat.prompt("use a subagent")

    def subagent_waiting(m):
        a = m.get("params", {}).get("action", {}) if m.get("method") == "action" else {}
        return a.get("type") == "chat/toolCallReady" and a.get("confirmationTitle") and "made-by-the-subagent" in a.get("toolInput", "")

    waiting = chat.wait(subagent_waiting, 120, "the subagent's approval")["params"]["action"]
    call = next(a for a in chat.actions() if a["type"] == "chat/toolCallStart" and a["toolCallId"] == waiting["toolCallId"])
    assert (call.get("_meta") or {}).get("subagent"), f"the call says it is the subagent's: {call}"
    chat.dispatch({"type": "chat/toolCallConfirmed", "turnId": waiting["turnId"], "toolCallId": waiting["toolCallId"], "approved": True,
                   "confirmed": "user-action"})
    assert eventually(lambda: in_instance(engine, claude, "test -e /tmp/made-by-the-subagent").returncode == 0, seconds=60), \
        "the subagent's approved command ran"
    chat.action("chat/toolCallComplete", 60, toolCallId=waiting["toolCallId"])
    # Claude Code may run the subagent's step again (it starts a background subagent over at times): whatever else it asks is approved
    deadline = time.time() + 180
    while time.time() < deadline:
        active = chat.state().get("activeTurn")
        if active is None:
            break
        for part in active["responseParts"]:
            call = part.get("toolCall") or {}
            if call.get("status") == "pending-confirmation":
                chat.dispatch({"type": "chat/toolCallConfirmed", "turnId": active["id"], "toolCallId": call["toolCallId"], "approved": True,
                               "confirmed": "user-action"})
        time.sleep(1)
    chat.idle(60)


def test_claude_codes_title_and_rename_reach_the_chat(chat, claude, engine):
    """The mod watches the main session's transcript for Claude Code's title lines. The hand-written ai-title line checks
    parsing and the offset reader; the real /rename in the TUI checks the integration."""
    turn = chat.prompt("tell me a title")
    chat.action("chat/turnComplete", 60, turnId=turn)
    transcript = in_instance(engine, claude, 'main=$(cat "$HOME/.egzo/main-session"); '
                             'find "$HOME/.claude/projects" -name "$main.jsonl" -print -quit').stdout.strip()
    assert transcript, "the main session has a transcript"
    appended = in_instance(engine, claude, "printf '\\n%s\\n' '{\"type\":\"ai-title\",\"aiTitle\":\"Title from Claude\"}' >> " + transcript)
    assert appended.returncode == 0, appended.stderr
    assert eventually(lambda: chat.state().get("title") == "Title from Claude", seconds=30), \
        f"Claude Code's own title is in the chat: {chat.state().get('title')!r}"
    terminal = claude.pty("agent attach", NAME, dimensions=(40, 140), timeout=60)
    shown = b""
    deadline = time.time() + 30
    while time.time() < deadline and b"tell me a title" not in shown:
        try:
            shown += terminal.read_nonblocking(65536, timeout=1)
        except pexpect.TIMEOUT:
            pass
        except pexpect.EOF:
            break
    assert b"tell me a title" in shown, "the TUI is showing the main session"
    terminal.send("/rename Renamed by hand\r")
    assert eventually(lambda: chat.state().get("title") == "Renamed by hand", seconds=30), \
        f"/rename reaches the chat: {chat.state().get('title')!r}"
    terminal.send(b"\x1d")
    terminal.expect(pexpect.EOF)


def test_a_restart_keeps_the_main_session_and_its_chat(chat, claude, engine):
    # the turns that showed a subagent's work while Claude Code was idle are the chat's own: Claude Code ran no turn, its transcript has none
    before = [t["message"]["text"] for t in chat.state()["turns"] if not t["message"]["text"].startswith("Subagent at work:")]
    assert before, "the specs before had turns"
    chat.close()
    claude.ok("agent stop", NAME, timeout=300)
    claude.ok("agent start", NAME, timeout=300)
    start_stub(engine, claude)
    again = eventually(lambda: _connect(engine, claude), seconds=120)
    assert again, "the helper is back"
    try:
        after = [t["message"]["text"] for t in again.state()["turns"]]
        assert after[:len(before)] == before, "the chat has its turns, restored from the helper's state file"
        turn = again.prompt("tell me a story")
        again.action("chat/turnComplete", 120, turnId=turn)
        assert again.said(turn) == STORY, "and goes on, streaming, in the resumed session"
    finally:
        again.close()


def test_reuse_after_a_template_change_keeps_the_main_session_and_its_chat(chat, claude, engine):
    before = [t["message"]["text"] for t in chat.state()["turns"] if not t["message"]["text"].startswith("Subagent at work:")]
    assert before, "the specs before had turns"
    chat.close()
    claude.ok("agent rm --force --keep-data", NAME, timeout=300)
    claude.up(document(claude.cc, V="2"))
    claude.ok("agent spawn", "cc", NAME, "--ahp", "--reuse", timeout=900)
    assert in_instance(engine, claude, "echo $V").stdout == "2\n", "the template is the new one"
    start_stub(engine, claude)
    again = eventually(lambda: _connect(engine, claude), seconds=120)
    assert again, "the helper is back"
    try:
        after = [t["message"]["text"] for t in again.state()["turns"]]
        assert after[:len(before)] == before, "the chat has its turns"
        turn = again.prompt("tell me a story")
        again.action("chat/turnComplete", 120, turnId=turn)
        assert again.said(turn) == STORY, "and goes on in the resumed session"
    finally:
        again.close()
