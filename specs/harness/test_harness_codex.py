# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Codex as an egzo harness (harness/codex): the real `codex` TUI, started with egzo's settings on its command line, with no first-run
question, reporting its life cycle through hooks, and never holding a real credential: a placeholder API key for an `openai` provider, or
the stand-ins of the project's ChatGPT sign-in, which the proxy keeps (`proxy/test_proxy_oauth.py`).

Codex signs in to the OAuth service of its profile that covers chatgpt.com, the built-in `chatgpt` or one of the project's own that
replaces it, and to no other: a profile shared with Claude Code agents also has `claude`, whose stand-ins are not Codex's.

No model is called. The sign-in is made against the stub provider of `oauthkit`, which answers as chatgpt.com under a service of the
project's own: what the sign-in of an `openai` provider does with auth.openai.com, which needs an account
(https://github.com/egzo-ai/egzo/issues/105). The stub also answers as Anthropic, for a `claude` sign-in."""

import json
import re
import time
import tomllib

import pexpect
import pytest

from oauthkit import ANTHROPIC, API, IDP, SERVICE, start_stub, stop_stub, sign_in, sign_in_claude
from support import agent, spec

API_KEY = "sk-proj-egzo-spec-not-a-real-key-" + "0" * 40
READY = rb"describe a task|Ask Codex to do anything"
NAMES = (IDP, API, "chatgpt.com", *ANTHROPIC)  # where the stub answers
UPSTREAM = {"upstream": {"ca": "./stub-ca.pem", "private_hosts": list(NAMES)}}
CODEX_SERVICE = {**SERVICE, "hosts": ["chatgpt.com"]}  # the project's own sign-in for chatgpt.com, with the stub's token URL
CLAUDE_SERVICE = {"hosts": ["api.anthropic.com"], "credential": {"method": "oauth", "token_url": "https://platform.claude.com/v1/oauth/token"}}
FIRST_RUN = [rb"Sign in with ChatGPT", rb"Use an OpenAI API key", rb"Do you trust", rb"Update available", rb"Welcome to Codex"]


@pytest.fixture(scope="module")
def sandbox(shared_project, engine, egzo):
    p = shared_project
    p.env["OPENAI_API_KEY"] = API_KEY
    image = engine.harness_image("codex", egzo.binary)
    start = start_stub(engine, p, engine.agent_image(), NAMES)
    quick = {"inject": {"human_quiet": "1s"}}
    p.up(
        spec(
            proxy=UPSTREAM,
            providers={"openai": {"type": "openai", "credential": "env/OPENAI_API_KEY"}, "chatgpt": {"type": "openai", "credential": {"method": "oauth"}}},
            egress={
                "stub": {"services": {"idp": CODEX_SERVICE}},
                "claude": {"services": {"claude": CLAUDE_SERVICE}},
            },
            workspaces={"scratch": {}},
            agents={
                # the unattended setting docs/harnesses.md shows, and one egzo has no key of its own for
                "codex": agent(harness="codex", image=image, provider="openai", workspaces=["scratch"],
                               settings={"approval_policy": "never", "model_reasoning_effort": "high"}, **quick),
                "signs-in": agent(harness="codex", image=image, provider="chatgpt", workspaces=["scratch"]),
                "stubbed": agent(harness="codex", image=image, egress="stub", workspaces=["scratch"]),
                "both": agent(harness="codex", image=image, egress="claude", provider="chatgpt", workspaces=["scratch"]),
            },
        ),
        timeout=1200,
    )
    p.stub = start()
    yield p
    stop_stub(engine, p)


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox):
    sandbox.retire()
    yield


def in_instance(engine, project, name, command):
    return engine.exec(engine.instance(project.name, name).name, "sh", "-c", command)


def codex_config(engine, project, name):
    read = in_instance(engine, project, name, "cat $HOME/.codex/config.toml")
    assert read.returncode == 0, read.stderr
    return tomllib.loads(read.stdout)


def codex_cmdline(engine, project, name):
    """The arguments of the native codex process (`codex` on the PATH is a node wrapper that starts it)."""
    return in_instance(engine, project, name, "tr '\\0' '\\n' < /proc/$(pgrep -n -x codex)/cmdline").stdout.splitlines()


ESCAPES = re.compile(rb"\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b.")


def text_of(output):
    """What a person reads in what the TUI wrote: every escape sequence a space, whitespace collapsed. Codex redraws only the cells that
    change, so a word next to a blank cell is reached by a cursor move, not by a space ("Sign\x1b[8;11Hin"): the same screen is written
    with or without its spaces, depending on what was on it before."""
    return re.sub(rb"\s+", b" ", ESCAPES.sub(b" ", output))


def screen_of(project, name, ready=READY, timeout=90):
    """What the TUI shows once it is drawn (ready is on it), read through `agent attach`, as text_of."""
    client = project.pty("agent attach", name, dimensions=(40, 140), timeout=timeout)
    output, deadline = b"", time.time() + timeout
    while not re.search(ready, text_of(output)):
        if time.time() > deadline:
            raise AssertionError(f"{ready!r} was never on the screen, which read: {text_of(output)[-3000:].decode(errors='replace')}")
        try:
            output += client.read_nonblocking(65536, timeout=1)
        except pexpect.TIMEOUT:
            pass
        except pexpect.EOF:
            raise AssertionError(f"the attach ended before {ready!r} was on the screen, which read: {text_of(output)[-3000:].decode(errors='replace')}")
    try:
        while True:  # the rest of the screen, until the TUI has drawn it all
            output += client.read_nonblocking(65536, timeout=1)
    except (pexpect.TIMEOUT, pexpect.EOF):
        pass
    client.send(b"\x1d")
    client.expect(pexpect.EOF)
    return text_of(output)


def events(project):
    return [json.loads(line) for line in project.ok("events").stdout.splitlines() if line.startswith("{")]


def wait_until(check, what, timeout):
    deadline = time.time() + timeout
    while time.time() < deadline:
        found = check()
        if found:
            return found
        time.sleep(1)
    raise AssertionError(f"timed out waiting for {what}")


def test_codex_with_an_api_key_starts_ready_with_egzos_settings_the_templates_and_its_stand_in_for_the_key(sandbox, engine):
    p = sandbox
    name = p.spawn("codex", "codex-1", timeout=900)
    assert in_instance(engine, p, name, "codex --version").returncode == 0
    assert in_instance(engine, p, name, "id -u").stdout.strip() == str(engine.uid)

    auth = json.loads(in_instance(engine, p, name, "cat $HOME/.codex/auth.json").stdout)
    assert auth["auth_mode"] == "apikey" and f"OPENAI_API_KEY={auth['OPENAI_API_KEY']}" in engine.instance(p.name, name).raw["Config"]["Env"] and auth["OPENAI_API_KEY"].startswith("egzo-ph-")
    assert API_KEY not in json.dumps(engine.instance(p.name, name).raw["Config"]["Env"])
    assert in_instance(engine, p, name, f"grep -rl '{API_KEY}' / --exclude-dir=proc --exclude-dir=sys 2>/dev/null || true").stdout.strip() == ""

    # egzo generates config.toml whole at every start: its defaults, the template's settings: and its own keys. Only the hooks' trust is on
    # the command line: hooks nobody reviewed run only with it.
    command = codex_cmdline(engine, p, name)
    assert "--dangerously-bypass-hook-trust" in command and "-c" not in command, command
    config = codex_config(engine, p, name)
    assert config["features"]["use_agent_identity"] is False and config["check_for_update_on_startup"] is False
    assert config["projects"]["/home/agent/workspace/scratch"]["trust_level"] == "trusted"
    assert config["approval_policy"] == "never" and config["model_reasoning_effort"] == "high", "the template's settings:"
    assert config["mcp_servers"]["egzo"]["url"] == "http://control:7777/mcp"
    assert set(config["hooks"]) == {"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PermissionRequest", "Stop"}
    assert in_instance(engine, p, name, "stat -c %a $HOME/.codex/config.toml").stdout.strip() == "600", "it holds the agent's credentials"

    screen = screen_of(p, name)
    for question in FIRST_RUN:
        assert not re.search(question, screen), f"first-run screen: {question!r}"


def test_codex_reports_idle_once_ready_and_is_told_a_message_is_waiting(sandbox):
    """No model is called: Codex's UserPromptSubmit hook reports the typed line as soon as it is submitted."""
    p = sandbox
    name = p.spawn("codex", "codex-2", timeout=900)

    def mine(kind):
        return [e for e in events(p) if e["type"] == kind and e.get("agent_name") == name]

    wait_until(lambda: (rows := mine("activity")) and rows[-1]["text"] == "idle", "codex to be reported idle", 60)
    sent = p.ok("message send", name, "hello from the operator").stdout.split()[1]
    typed = wait_until(lambda: [e["data"]["prompt"] for e in mine("state") if e.get("data", {}).get("prompt")], "the hook to report the prompt", 60)
    assert typed[0] == f"check egzo message {sent} and handle the request for me."


def test_codex_config_is_written_again_at_every_start(sandbox, engine):
    """What a person or the agent writes into config.toml (a model picked in the TUI, a key of their own) is gone at the next start, and
    Codex starts on the generated file without asking anything."""
    p = sandbox
    name = p.spawn("codex", "codex-3", timeout=900)
    # Codex rewrites config.toml as it starts (it adds its own [tui] state), so an edit made before its TUI is drawn can be written over.
    # The edit is made once Codex is up: then only the restart can remove it.
    screen_of(p, name)
    # a key of the user's (Codex writes some of its own state there at every start too, as [tui] screen_reader_detection_done, so the
    # spec uses one it does not write) and a changed approval policy
    changed = in_instance(engine, p, name, "sed -i 's/^approval_policy = .*/approval_policy = \"on-request\"\\nmodel_reasoning_summary = \"detailed\"/' "
                                           "$HOME/.codex/config.toml && grep -q model_reasoning_summary $HOME/.codex/config.toml")
    assert changed.returncode == 0, changed.stderr
    p.ok("restart", name)
    wait_until(lambda: in_instance(engine, p, name, "pgrep -x codex").returncode == 0, "codex to start again", 120)
    config = codex_config(engine, p, name)
    assert config["approval_policy"] == "never" and "model_reasoning_summary" not in config, config
    screen = screen_of(p, name)
    for question in FIRST_RUN:
        assert not re.search(question, screen), f"first-run screen: {question!r}"


def test_without_a_sign_in_codex_offers_its_own_sign_in_and_spawn_says_so(sandbox, engine):
    p = sandbox
    name = "signs-in-1"
    spawned = p.ok("agent spawn signs-in", name, timeout=900)
    assert "chatgpt" in spawned.stderr and "sign in" in spawned.stderr, spawned.stderr
    assert in_instance(engine, p, name, "test -e $HOME/.codex/auth.json && echo yes || echo no").stdout.strip() == "no"
    screen = screen_of(p, name, ready=rb"Sign in with Device Code")
    assert re.search(rb"one-time code", screen)


def test_a_new_codex_agent_gets_the_stand_ins_of_the_projects_sign_in(sandbox, engine):
    p = sandbox
    first = p.spawn("stubbed", "stubbed-1", timeout=900)
    held = sign_in(engine, p, first)

    second = p.spawn("stubbed", "stubbed-2", timeout=900)
    auth = json.loads(in_instance(engine, p, second, "cat $HOME/.codex/auth.json").stdout)
    assert auth["auth_mode"] == "chatgpt" and auth["OPENAI_API_KEY"] is None
    tokens = auth["tokens"]
    assert tokens["refresh_token"] == held["refresh_token"], "the stand-in of the project's sign-in, not a new one"
    assert tokens["access_token"].split(".")[2].startswith("egzo-") and tokens["id_token"].split(".")[2].startswith("egzo-")
    assert all(token not in json.dumps(r) for r in p.stub.requests() for token in tokens.values()), "a stand-in never reaches the provider"
    assert "approval_policy" not in codex_config(engine, p, second), "without settings:, Codex's own default"
    screen = screen_of(p, second)
    assert not re.search(rb"Sign in with", screen), "with the project's sign-in, Codex starts signed in"
    assert IDP not in in_instance(engine, p, second, "cat $HOME/.codex/auth.json").stdout


def test_a_codex_agent_is_not_given_the_stand_ins_of_another_sign_in_of_its_profile(sandbox, engine):
    """A profile with a sign-in of its own at Anthropic, beside the agent's `chatgpt` provider: with only the other one signed in, a new Codex agent
    starts without a sign-in, and spawn notes only the one Codex uses (https://github.com/egzo-ai/egzo/issues/95)."""
    p = sandbox
    first = "both-1"
    spawned = p.ok("agent spawn both", first, timeout=900)
    notes = [line for line in spawned.stderr.splitlines() if "has no sign-in" in line]
    assert len(notes) == 1 and "OAuth service chatgpt " in notes[0], spawned.stderr
    held = sign_in_claude(engine, p, first)
    assert held["access_token"].startswith("egzo-"), held

    second = p.spawn("both", "both-2", timeout=900)
    env = engine.instance(p.name, second).raw["Config"]["Env"]
    assert not [entry for entry in env if entry.startswith("EGZO_CODEX_AUTH=")], "the Claude sign-in is not Codex's"
    assert in_instance(engine, p, second, "test -e $HOME/.codex/auth.json && echo yes || echo no").stdout.strip() == "no"
