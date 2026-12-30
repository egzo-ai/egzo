# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The harness integrations: Claude Code, OpenCode and pi as images egzo runs, in their native TUI.

Every integration must: run the harness with its own defaults and the template's settings: on top (its keys are the harness's own, written
verbatim into the config file egzo generates at every start), skip every first-run prompt, report its life cycle through states they report, reach the control sidecar's MCP tools, run as the
invoking user, and never hold a real credential.
The images are the real ones from `harness/<name>/Dockerfile`; no model is called, so no credential is needed.

One project is up for the whole module, with a template for each way these specs set a harness up (a workspace, two, a model, a prompt,
settings: that make it run unattended, a subscription token, a scripted model); an instance is spawned for what a spec reads, and removed after it.

A scripted model (fixtures/model_stub.mjs) stands in for the Anthropic API inside the instance, on its own localhost, which never goes through
the proxy: it does not think, it answers the harness's turn with the tool calls a spec needs, so the real agent loop runs (a shell command, an
egzo MCP tool) with no credential and no model."""

import base64
import json
import os
import re
import subprocess
import time
from pathlib import Path

import pexpect
import pytest

from conftest import LABEL_PREFIX
from support import UNATTENDED, agent, spec

HARNESSES = ["claude-code", "opencode", "pi"]
FIXTURES = Path(__file__).parent.parent / "fixtures"
STUB_PORT = 8124
STUB_LOG = "/tmp/model-stub.log"
# the templates whose harness talks to the scripted model: Claude Code reads its base URL from the environment, OpenCode from its config
SCRIPTED = {"claude-code": "cc-scripted", "opencode": "oc-scripted", "pi": "pi-mock"}
PROVIDERS = {
    "anthropic": {"type": "anthropic", "credential": "env/ANTHROPIC_API_KEY"},
    "subscription": {"type": "anthropic", "credential": {"method": "setup-token", "secret": "env/CLAUDE_CODE_OAUTH_TOKEN"}},
}
OAUTH_TOKEN = "sk-ant-oat01-egzo-spec-not-a-real-token-" + "0" * 40
API_KEY = "sk-ant-egzo-spec-not-a-real-key-0000000000"
# what each harness prints when its prompt is ready, and what must never appear before that
PROMPT_READY = {"claude-code": rb"auto mode on|bypass permissions on|\? for shortcuts|shift\+tab to cycle", "opencode": rb"Ask anything",
                "pi": rb"\(auto\)|ctrl\+o more"}
BINARY = {"claude-code": "claude", "opencode": "opencode", "pi": "pi"}
# what pi records in its settings.json by itself at start: the version it last showed the changelog for (none on a fresh file)
PI_OWN_STATE = {"lastChangelogVersion"}
# the settings: of cc-settings: unattended, and a permission rule of the template's beside the workspaces egzo lists in the same object
SIBLING_RULE = "Bash(echo sibling-rule)"
CC_SETTINGS = {**UNATTENDED["claude-code"], "permissions": {**UNATTENDED["claude-code"]["permissions"], "allow": [SIBLING_RULE]}}
# a stdio MCP server of the template's own, which answers what OpenCode asks to list its tools
MINE_MCP = (
    "require('readline').createInterface({input: process.stdin}).on('line', line => { const m = JSON.parse(line); if (m.id === undefined) return;"
    " const result = m.method === 'initialize' ? {protocolVersion: m.params.protocolVersion, capabilities: {tools: {}}, serverInfo: {name: 'mine', version: '1'}}"
    " : m.method === 'tools/list' ? {tools: []} : {}; process.stdout.write(JSON.stringify({jsonrpc: '2.0', id: m.id, result}) + '\\n') })"
)
# the settings: of oc-settings: unattended, a key egzo's opencode.json sets otherwise (share), and an MCP server beside egzo's
OC_SETTINGS = {**UNATTENDED["opencode"], "share": "manual", "mcp": {"servers": {"mine": {"type": "local", "command": ["node", "-e", MINE_MCP]}}}}
FIRST_RUN = [
    rb"Choose the text style", rb"Let's get started", rb"Do you trust", rb"trust the files", rb"Yes, I trust",
    rb"Bypass Permissions mode", rb"WARNING: Claude Code running in Bypass", rb"Detected a custom API key",
    rb"Select login method", rb"Paste code here", rb"Sign in", rb"Welcome to Claude Code", rb"auto mode your default",
]


@pytest.fixture(scope="module")
def sandbox(shared_project, engine, egzo):
    p = shared_project
    p.env.update({"ANTHROPIC_API_KEY": API_KEY, "CLAUDE_CODE_OAUTH_TOKEN": OAUTH_TOKEN})
    (p.root / "coder.md").write_text("Always answer in rhyme.\n")
    cc, oc, pimg = engine.harness_image("claude-code", egzo.binary), engine.harness_image("opencode", egzo.binary), engine.harness_image("pi", egzo.binary)
    quick = {"inject": {"human_quiet": "1s"}}
    p.up(
        spec(
            providers=PROVIDERS,
            egress={"default": {"allow": ["platform.claude.com"]}},
            workspaces={"scratch": {}, "one": {}, "two": {}},
            local_ports={"bind": "127.0.0.1"},
            agents={
                "claude-code": agent(harness="claude-code", image=cc, provider="anthropic", workspaces=["scratch"], **quick),
                "opencode": agent(harness="opencode", image=oc, provider="anthropic", workspaces=["scratch"], **quick),
                "pi": agent(harness="pi", image=pimg, provider="anthropic", workspaces=["scratch"], **quick),
                "pi-two": agent(harness="pi", image=pimg, provider="anthropic", workspaces=["one", "two"]),
                "pi-model": agent(harness="pi", image=pimg, provider="anthropic", model="claude-sonnet-5-5", prompt="./coder.md"),
                "pi-settings": agent(harness="pi", image=pimg, provider="anthropic", model="claude-sonnet-5-5", settings={"defaultThinkingLevel": "high", "retry": {"maxRetries": 5}}),
                "pi-mock": agent(harness="pi", image=pimg, provider="anthropic", workspaces=["scratch"], model="claude-sonnet-5-5", **quick),
                "cc-two": agent(harness="claude-code", image=cc, provider="anthropic", workspaces=["one", "two"]),
                "cc-model": agent(harness="claude-code", image=cc, provider="anthropic", model="claude-sonnet-5-5", prompt="./coder.md"),
                "cc-settings": agent(harness="claude-code", image=cc, provider="anthropic", workspaces=["one", "two"], workdir="one", settings=CC_SETTINGS),
                "cc-oauth": agent(harness="claude-code", image=cc, provider="subscription"),
                "oc-model": agent(harness="opencode", image=oc, provider="anthropic", model="claude-sonnet-5-5", prompt="./coder.md"),
                "oc-settings": agent(harness="opencode", image=oc, provider="anthropic", settings=OC_SETTINGS),
                "cc-scripted": agent(harness="claude-code", image=cc, provider="anthropic", workspaces=["scratch"], model="claude-sonnet-5-5",
                                     env={"ANTHROPIC_BASE_URL": f"http://127.0.0.1:{STUB_PORT}"},
                                     settings=UNATTENDED["claude-code"], **quick),
                # OpenCode takes a provider's base URL from its config, which is the template's settings:
                "oc-scripted": agent(harness="opencode", image=oc, provider="anthropic", workspaces=["scratch"], model="claude-sonnet-5-5",
                                     settings={**UNATTENDED["opencode"], "provider": {"anthropic": {"options": {"baseURL": f"http://127.0.0.1:{STUB_PORT}/v1"}}}},
                                     **quick),
                "cc-shared": agent(harness="claude-code", image=cc, provider="anthropic", workspaces=["scratch", "two:ro"]),
                "cc-ports": agent(harness="claude-code", image=cc, provider="anthropic", ports={"web": "5173/http", "db": "5432/tcp"}),
                "emit": agent(harness="custom", image=engine.session_image(egzo.binary), env={"FAKE_TUI": "emit"}),
            },
        ),
        timeout=900,
    )
    return p


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox):
    sandbox.retire()
    yield


def in_instance(engine, project, name, command):
    return engine.exec(engine.instance(project.name, name).name, "sh", "-c", command)


def read(engine, project, name, path):
    result = in_instance(engine, project, name, f"cat {path}")
    assert result.returncode == 0, f"{path}: {result.stderr}"
    return result.stdout


def read_json(engine, project, name, path):
    return json.loads(read(engine, project, name, path))


def cmdline(engine, project, name, process):
    # The harness itself is the process whose parent is not another process of the same name: a child it just forked still
    # has the parent's comm until it execs its own program (Claude Code runs `rg --version` at startup), so pgrep -n could
    # read that child's command line instead of the TUI's.
    script = (
        f"for p in /proc/[0-9]*; do "
        f"[ \"$(cat \"$p/comm\" 2>/dev/null)\" = \"{process}\" ] || continue; "
        f"ppid=$(awk '/^PPid:/ {{print $2}}' \"$p/status\" 2>/dev/null); "
        f"[ -n \"$ppid\" ] && [ \"$(cat \"/proc/$ppid/comm\" 2>/dev/null)\" = \"{process}\" ] && continue; "
        f"tr '\\0' ' ' < \"$p/cmdline\" 2>/dev/null; break; "
        f"done"
    )
    return in_instance(engine, project, name, script).stdout


def process_env(engine, project, name, process):
    """The environment of the harness's own process (see cmdline), which holds what egzo's plan added to the container's. It is read
    whole (base64), since a value may hold newlines."""
    script = (
        f"for p in /proc/[0-9]*; do "
        f"[ \"$(cat \"$p/comm\" 2>/dev/null)\" = \"{process}\" ] || continue; "
        f"ppid=$(awk '/^PPid:/ {{print $2}}' \"$p/status\" 2>/dev/null); "
        f"[ -n \"$ppid\" ] && [ \"$(cat \"/proc/$ppid/comm\" 2>/dev/null)\" = \"{process}\" ] && continue; "
        f"base64 -w0 < \"$p/environ\" 2>/dev/null; break; "
        f"done"
    )
    raw = base64.b64decode(in_instance(engine, project, name, script).stdout.strip()).decode()
    return dict(entry.split("=", 1) for entry in raw.split("\0") if "=" in entry)


def json_document(text):
    """The first JSON document in a command's output that starts a line: what a harness prints, past any warning before it."""
    decoder = json.JSONDecoder()
    for match in re.finditer(r"^[\[{]", text, re.MULTILINE):
        try:
            return decoder.raw_decode(text, match.start())[0]
        except json.JSONDecodeError:
            continue
    raise AssertionError(f"no JSON document in {text!r}")


def screen_text(raw):
    """What a terminal shows, from the bytes a TUI wrote: escape sequences and runs of whitespace taken out, so that a word the TUI
    placed with cursor moves reads whole."""
    return re.sub(rb"\s+", b"", re.sub(rb"\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b.", b"", raw))


def drain(client, seconds):
    """Every byte the TUI writes for the next seconds."""
    out, end = b"", time.time() + seconds
    while time.time() < end:
        try:
            out += client.read_nonblocking(65536, timeout=0.5)
        except pexpect.TIMEOUT:
            pass
        except pexpect.EOF:
            break
    return out


def restart(engine, project, name, process):
    """Stop and start an instance: its container starts again from its home, and egzo's plan runs again. It returns once the
    harness's process runs, which egzo starts after writing the plan."""
    project.ok("agent stop", name, timeout=300)
    project.ok("agent start", name, timeout=300)
    deadline = time.time() + 180
    while not cmdline(engine, project, name, process).strip():
        assert time.time() < deadline, f"{process} did not start again in {name}"
        time.sleep(2)


def env_of(engine, project, name):
    return dict(e.split("=", 1) for e in engine.instance(project.name, name).raw["Config"]["Env"])


def events(project):
    return [json.loads(line) for line in project.ok("events").stdout.splitlines() if line.startswith("{")]


def render(output, rows, cols):
    """The screen a terminal of rows x cols shows after output, as text: the cursor moves and erasures a TUI draws with are
    followed, anything else that is not text is dropped."""
    grid = [[" "] * cols for _ in range(rows)]
    row = col = 0
    for match in re.finditer(r"\x1b\[([0-9;?<>=]*)([A-Za-z@`~])|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1bP.*?\x1b\\|\x1b_.*?\x1b\\|\x1b.|(.)", output, re.S):
        params, final, char = match.group(1), match.group(2), match.group(3)
        if char is not None:
            if char == "\r":
                col = 0
            elif char == "\n":
                row = min(row + 1, rows - 1)
            elif char >= " ":
                if col < cols:
                    grid[row][col] = char
                col = min(col + 1, cols)
            continue
        if final is None or params.startswith("?"):
            continue
        numbers = [int(n) if n.isdigit() else 0 for n in params.split(";")]
        first = numbers[0] or 1
        if final in "Hf":
            row = min(max(first, 1), rows) - 1
            col = min(max(numbers[1] if len(numbers) > 1 and numbers[1] else 1, 1), cols) - 1
        elif final == "A":
            row = max(row - first, 0)
        elif final == "B":
            row = min(row + first, rows - 1)
        elif final == "C":
            col = min(col + first, cols - 1)
        elif final == "D":
            col = max(col - first, 0)
        elif final in "G`":
            col = min(first, cols) - 1
        elif final == "d":
            row = min(first, rows) - 1
        elif final == "J" and numbers[0] in (2, 3):
            grid = [[" "] * cols for _ in range(rows)]
        elif final == "K":
            start, end = {0: (col, cols), 1: (0, col + 1), 2: (0, cols)}.get(numbers[0], (col, cols))
            grid[row][start:end] = [" "] * (end - start)
        elif final == "X":
            grid[row][col:col + first] = [" "] * len(grid[row][col:col + first])
    return "\n".join("".join(line).rstrip() for line in grid).strip("\n")


def read_screen(project, name, seconds=8):
    """What the agent's TUI shows, rendered: attach's own warnings go to its stderr, dropped here, and what is left is what the TUI draws,
    its recent output and then the repaint the holder asks of it for a client that attaches."""
    argv = [project.egzo.binary, "agent", "attach", "--read-only", name]
    environment = {**os.environ, **project.env}
    environment.pop("EGZO_PROJECT_NAME", None)
    client = pexpect.spawn("sh", ["-c", 'exec "$@" 2>/dev/null', "sh", *argv], cwd=project.root, env=environment,
                           dimensions=(40, 140), timeout=60)
    shown = b""
    deadline = time.time() + seconds
    while time.time() < deadline:
        try:
            shown += client.read_nonblocking(65536, timeout=1)
        except pexpect.TIMEOUT:
            continue
        except pexpect.EOF:
            break
    client.send(b"\x1d")
    client.expect(pexpect.EOF)
    return render(shown.decode("utf-8", "replace"), 40, 140)


def session_dump(engine, project, name):
    """What a harness that did not report its session shows: its events, its processes, OpenCode's log and its screen. Each part is
    best-effort, so a part that fails to read never hides the timeout."""
    def part(read):
        try:
            return read()
        except Exception as error:  # noqa: BLE001 - a diagnostic must not replace the failure it explains
            return f"(unreadable: {error!r})"

    log = "for f in $(ls -t $HOME/.local/share/opencode/log/*.log 2>/dev/null | head -2); do echo \"== $f\"; tail -60 \"$f\"; done"
    return "\n".join([
        "events:", part(lambda: "\n".join(json.dumps(e) for e in events(project) if e.get("agent_name") == name)),
        "processes:", part(lambda: in_instance(engine, project, name, "ps -eo pid,ppid,args").stdout),
        "OpenCode's log:", part(lambda: in_instance(engine, project, name, log).stdout),
        "screen:", part(lambda: read_screen(project, name)),
    ])


def wait_until(check, what, timeout, context=None):
    deadline = time.time() + timeout
    while time.time() < deadline:
        found = check()
        if found:
            return found
        time.sleep(1)
    raise AssertionError(f"timed out waiting for {what}" + (f"\n{context()}" if context else ""))


@pytest.mark.parametrize("harness", HARNESSES)
def test_the_harness_runs_as_the_invoking_user_in_its_workspace_with_no_real_credential_and_keeps_its_home(sandbox, engine, egzo, harness):
    p = sandbox
    name = p.spawn(harness, f"{harness}-1", timeout=900)
    assert in_instance(engine, p, name, "id -u").stdout.strip() == str(engine.uid)
    # The home of the user is the home the harness keeps its state in: ssh takes ~/.ssh from the passwd entry, not from $HOME.
    entry = in_instance(engine, p, name, 'getent passwd "$(id -u)"').stdout.strip().split(":")
    assert entry[5] == "/home/agent", f"the passwd entry of the user says {entry}"
    version = in_instance(engine, p, name, f"{BINARY[harness]} --version")
    assert version.returncode == 0 and re.search(r"\d+\.\d+", version.stdout), version.stderr
    for tool in ("egzo", "git", "curl", "rg", "node", "python3", "jq"):
        assert in_instance(engine, p, name, f"command -v {tool}").returncode == 0, f"{tool} is missing from the harness image"
    # git >= 2.48: egzo makes worktrees with relative links; Node: a version Playwright supports (22, 24 or 26)
    git = re.search(r"(\d+)\.(\d+)", in_instance(engine, p, name, "git --version").stdout)
    assert git and (int(git[1]), int(git[2])) >= (2, 48), f"git {git and git[0]} is older than 2.48"
    node = re.search(r"v(\d+)\.", in_instance(engine, p, name, "node --version").stdout)
    assert node and int(node[1]) >= 22, f"node {node and node[0]} is older than 22"
    # an agent installs a project's Python packages into a virtual environment of its own, with that environment's pip
    venv = in_instance(engine, p, name, "python3 -m venv /tmp/spec-venv && /tmp/spec-venv/bin/pip --version")
    assert venv.returncode == 0, f"python3 -m venv does not give a working pip: {venv.stderr}"

    # The harness is the program egzo's session holder (`egzo agent run -- <harness>`, the image's entrypoint) started. Its own children
    # can match its name with a cwd of their own (OpenCode's `opencode.exe serve --service` runs in its home), so take the holder's child.
    # Command lines hold newlines (Claude Code's carries egzo's prompt), so the listing turns them into spaces like the NULs.
    listing = (
        "for p in /proc/[0-9]*; do c=$(tr '\\0\\n' '  ' < $p/cmdline 2>/dev/null) && [ -n \"$c\" ] || continue; "
        "printf '%s\\t%s\\t%s\\t%s\\n' ${p#/proc/} \"$(awk '/^PPid:/ {print $2}' $p/status)\" \"$(readlink $p/cwd)\" \"$c\"; done"
    )
    processes = [line.split("\t", 3) for line in in_instance(engine, p, name, listing).stdout.splitlines()]
    holders = {pid for pid, _, _, command in processes if command.startswith("/usr/local/bin/egzo agent run ")}
    seen = "\n".join(f"{pid} (parent {ppid}) in {cwd}: {command}" for pid, ppid, cwd, command in processes if re.search("claude|opencode|egzo|pi", command))
    assert [cwd for _, ppid, cwd, _ in processes if ppid in holders] == ["/home/agent/workspace/scratch"], f"it starts in its workspace and stays up:\n{seen}"
    assert engine.instance(p.name, name).raw["State"]["Running"]

    assert API_KEY not in json.dumps(engine.instance(p.name, name).raw["Config"]["Env"])
    leaked = in_instance(engine, p, name, "grep -rl 'sk-ant-egzo-spec' / --exclude-dir=proc --exclude-dir=sys 2>/dev/null || true")
    assert leaked.stdout.strip() == "", "no real credential is inside the agent"

    # first run: nothing to answer
    client = p.pty("agent attach", name, dimensions=(40, 120), timeout=90)
    client.expect(PROMPT_READY[harness], timeout=90)
    time.sleep(1)
    screen = client.before + client.after
    try:
        while True:
            screen += client.read_nonblocking(65536, timeout=1)
    except (pexpect.TIMEOUT, pexpect.EOF):
        pass
    for question in FIRST_RUN:
        assert not re.search(question, screen), f"first-run prompt on screen: {question!r}"
    client.send(b"\x1d")
    client.expect(pexpect.EOF)

    # its conversation home survives a stop and start, and goes with the instance
    in_instance(engine, p, name, "echo kept > $HOME/marker")
    p.ok("stop", name)
    p.ok("start", name, timeout=300)
    assert read(engine, p, name, "$HOME/marker").strip() == "kept"
    p.ok("agent rm --force", name)
    assert not [r for r in engine.resources(p.name) if r.kind == "volume" and r.name.endswith(f"{name}-home")]


def test_an_agent_with_ports_is_told_them_and_one_without_is_told_nothing_about_ports(sandbox, engine):
    p = sandbox
    ported, plain = p.spawn("cc-ports", "cc-p", timeout=900), p.spawn("claude-code", "cc-q", timeout=900)
    told = read(engine, p, ported, "$HOME/.egzo/instructions.md")
    for needed in ("web (port 5173, http)", "db (port 5432, tcp)", "0.0.0.0", "expose(name, where)", "unexpose(name)", '"local"'):
        assert needed in told, f"an agent with ports is not told {needed}"
    assert '"hub"' not in told, "this project names no hub, so the agent is not offered one"
    env = json.loads(env_of(engine, p, ported)["EGZO_PORTS"])
    assert env == {"ports": {"web": "5173/http", "db": "5432/tcp"}, "hub": False, "local": True}
    untold = read(engine, p, plain, "$HOME/.egzo/instructions.md")
    assert "expose" not in untold and "0.0.0.0" not in untold
    assert "EGZO_PORTS" not in env_of(engine, p, plain)
    assert not [r for r in engine.resources(p.name) if r.name == f"{p.name}-{plain}-relay-1"], "an agent without ports has no relay"


def test_an_agent_is_told_its_directory_workspaces_and_one_without_workspaces_is_told_nothing_about_them(sandbox, engine):
    p = sandbox
    shared, plain = p.spawn("cc-shared", "cc-s", timeout=900), p.spawn("cc-ports", "cc-n", timeout=900)
    told = read(engine, p, shared, "$HOME/.egzo/instructions.md")
    for needed in ("/home/agent/workspace/scratch", "/home/agent/workspace/two", "read-only for you", "you can read and write it", "sees the same files"):
        assert needed in told, f"an agent with directory workspaces is not told {needed}"
    for needed in ("Your files:", "/home/agent is your disk.", "/tmp and /var/tmp are memory",
                   "The places where you can leave a file for a person (they open them on the machine that runs this project, with the engine's tools):",
                   '- /home/agent/workspace/scratch (the directory workspace "scratch")'):
        assert needed in told, f"an agent is not told about its files: {needed}"
    assert "/home/agent/workspace/two (the directory workspace" not in told, "a :ro workspace is not a place to leave a file"
    assert "Files page" not in told, "this project names no hub"
    assert "git show" not in told, "an agent with no git workspace is not told how to hand over commits"
    assert json.loads(env_of(engine, p, shared)["EGZO_WORKSPACE_INFO"]) == [
        {"name": "scratch", "kind": "directory", "path": "/home/agent/workspace/scratch", "mode": "rw"},
        {"name": "two", "kind": "directory", "path": "/home/agent/workspace/two", "mode": "ro"},
    ]
    assert json.loads(env_of(engine, p, shared)["EGZO_FILES_INFO"]) == {"home": True, "hub": False}
    untold = read(engine, p, plain, "$HOME/.egzo/instructions.md")
    assert "Your workspaces" not in untold
    assert "Your files:" in untold and "People cannot open any file you write" in untold
    assert "EGZO_WORKSPACE_INFO" not in env_of(engine, p, plain)
    assert json.loads(env_of(engine, p, plain)["EGZO_FILES_INFO"]) == {"home": True, "hub": False}


def test_claude_code_runs_with_its_own_permission_mode_trusts_its_workspaces_reports_to_control_and_reaches_its_tools(sandbox, engine):
    p = sandbox
    scratch, two, model = (p.spawn(t, name, timeout=900) for t, name in (("claude-code", "cc-a"), ("cc-two", "cc-b"), ("cc-model", "cc-c")))

    settings = read_json(engine, p, scratch, "$HOME/.claude/settings.json")
    # no permission mode from egzo: not on the command line, not in the settings, and no dialog skipped for a mode it did not pick
    assert "defaultMode" not in settings.get("permissions", {}) and "skipDangerousModePermissionPrompt" not in settings
    command = cmdline(engine, p, scratch, "claude")
    assert "--permission-mode" not in command and "--settings" not in command, command
    state = read_json(engine, p, scratch, "$HOME/.claude.json")
    assert state["hasCompletedOnboarding"] is True and "IS_SANDBOX=1" in engine.instance(p.name, scratch).raw["Config"]["Env"]
    assert state["projects"]["/home/agent/workspace/scratch"]["hasTrustDialogAccepted"] is True
    env = env_of(engine, p, scratch)
    assert env["ANTHROPIC_API_KEY"].startswith("egzo-ph-") and env["ANTHROPIC_API_KEY"] != env_of(engine, p, two)["ANTHROPIC_API_KEY"], \
        "the agent's own stand-in, from the anthropic service"
    assert state["customApiKeyResponses"]["approved"] == [env["ANTHROPIC_API_KEY"][-20:]], "the agent's key must be pre-approved"

    for hook, reported in (("SessionStart", "idle"), ("UserPromptSubmit", "working"), ("PreToolUse", "working"), ("PostToolUse", "working"), ("Stop", "idle")):
        commands = [h["command"] for group in settings["hooks"][hook] for h in group["hooks"]]
        assert f"egzo state {reported} --reason {hook}" in commands, hook
    notifications = {group["matcher"]: [h["command"] for h in group["hooks"]] for group in settings["hooks"]["Notification"]}
    assert any("egzo state idle" in c for c in notifications["idle_prompt"]) and any("egzo state blocked" in c for c in notifications["permission_prompt|elicitation_dialog"])
    # the MCP servers are in a file egzo generates, given with --mcp-config, not in Claude Code's state file
    assert "--mcp-config /home/agent/.egzo/claude-mcp.json" in command, command
    assert "mcpServers" not in state, "Claude Code's state file holds no server and no credential of egzo's"
    servers = read_json(engine, p, scratch, "$HOME/.egzo/claude-mcp.json")["mcpServers"]
    server = servers["egzo"]
    assert server["type"] == "http" and server["url"] == "http://control:7777/mcp" and server["headers"]["Authorization"].startswith("Basic ")
    assert in_instance(engine, p, scratch, "stat -c %a $HOME/.egzo/claude-mcp.json").stdout.strip() == "600", "it holds the agent's credentials"
    # egzo's tools stay on the model's tool list, by the names the instructions use; the browser's stay behind tool search, where
    # Claude Code puts every MCP server's tools by default
    assert server["alwaysLoad"] is True
    assert "alwaysLoad" not in servers.get("playwright", {})

    # that the model gets egzo's instructions, and exactly what it gets, is pinned by test_harness_happy_path.py and project/test_project_start.py

    several_state = read_json(engine, p, two, "$HOME/.claude.json")
    several_settings = read_json(engine, p, two, "$HOME/.claude/settings.json")
    for workspace in ("one", "two"):
        assert several_state["projects"][f"/home/agent/workspace/{workspace}"]["hasTrustDialogAccepted"] is True
        assert f"/home/agent/workspace/{workspace}" in several_settings["permissions"]["additionalDirectories"]

    # the model is in settings.json, the one place Claude Code reads it from (test_a_scripted_model... sees it ask for that model)
    assert read_json(engine, p, model, "$HOME/.claude/settings.json")["model"] == "claude-sonnet-5-5"
    assert "--model" not in cmdline(engine, p, model, "claude")
    text = read(engine, p, model, "$HOME/.egzo/instructions.md")
    assert "Always answer in rhyme." in text and "get_message" in text, "the prompt file is added to the instructions"



def test_claude_code_settings_are_the_templates_with_egzos_keys_and_bypass_permissions_when_they_say_so(sandbox, engine):
    """egzo generates ~/.claude/settings.json whole at every start: the template's settings: verbatim, with egzo's own keys (its hooks, the
    workspaces) in the same objects. Bypass mode as root needs IS_SANDBOX, which egzo always sets, and the dialog that asks to enable it is
    the template's to skip. A change made to the file since, by a person, the agent or Claude Code, is gone at the next start: the
    template wins."""
    p = sandbox
    name = p.spawn("cc-settings", "cc-s", timeout=900)
    command = cmdline(engine, p, name, "claude")
    assert "--settings" not in command, command
    settings = read_json(engine, p, name, "$HOME/.claude/settings.json")
    assert {key: value for key, value in settings.items() if key != "hooks"} == {
        **CC_SETTINGS,
        "permissions": {**CC_SETTINGS["permissions"], "additionalDirectories": ["/home/agent/workspace/one", "/home/agent/workspace/two"]},
    }, settings
    assert "IS_SANDBOX=1" in engine.instance(p.name, name).raw["Config"]["Env"]
    # a person or the agent names another mode in the file: the next start puts the template's back
    changed = in_instance(engine, p, name, "f=$HOME/.claude/settings.json; jq '.permissions.defaultMode = \"acceptEdits\" | .theme = \"light\"' $f > /tmp/s && cat /tmp/s > $f")
    assert changed.returncode == 0, changed.stderr
    restart(engine, p, name, "claude")
    again = read_json(engine, p, name, "$HOME/.claude/settings.json")
    assert again["permissions"]["defaultMode"] == "bypassPermissions" and "theme" not in again, again
    client = p.pty("agent attach", name, dimensions=(40, 120), timeout=90)
    client.expect(PROMPT_READY["claude-code"], timeout=90)
    time.sleep(1)
    screen = client.before + client.after + drain(client, 3)
    text = screen_text(screen)
    assert b"bypasspermissionson" in text, f"Claude Code is in the mode the template's settings name: {text[-2000:]!r}"
    for question in FIRST_RUN:
        assert not re.search(question.replace(rb" ", rb""), text), f"first-run prompt on screen: {question!r}"
    # /permissions shows what Claude Code read: the template's rule (Allow), and egzo's directories (Workspace, the last tab), which
    # lists those outside the one it started in (workdir: one)
    client.send(b"/permissions")
    time.sleep(1)
    client.send(b"\r")
    allow = screen_text(drain(client, 5))
    assert SIBLING_RULE.replace(" ", "").encode() in allow, f"the template's rule is in Claude Code's permissions: {allow[-2000:]!r}"
    for _ in range(4):
        client.send(b"\x1b[C")
        time.sleep(0.5)
    workspace = screen_text(drain(client, 3))
    assert b"Startedin:/home/agent/workspace/one" in workspace, workspace[-2000:]
    assert b"/home/agent/workspace/two" in workspace, f"egzo's directory is in Claude Code's permissions: {workspace[-2000:]!r}"
    client.send(b"\x1b")
    time.sleep(0.5)
    client.send(b"\x1d")
    client.expect(pexpect.EOF)


def test_claude_code_drops_a_setting_the_template_does_not_have_at_its_next_start(sandbox, engine):
    """A key written into settings.json that the template does not have (a mode a person picked, or one an image shipped) is gone at the
    next start, and Claude Code runs with its own defaults again."""
    p = sandbox
    name = p.spawn("cc-two", "cc-gone", timeout=900)
    left = in_instance(engine, p, name, "f=$HOME/.claude/settings.json; "
                                        "jq '.permissions.defaultMode = \"bypassPermissions\" | .skipDangerousModePermissionPrompt = true' $f > /tmp/s && cat /tmp/s > $f")
    assert left.returncode == 0, left.stderr
    restart(engine, p, name, "claude")
    settings = read_json(engine, p, name, "$HOME/.claude/settings.json")
    assert "defaultMode" not in settings["permissions"] and "skipDangerousModePermissionPrompt" not in settings, settings
    client = p.pty("agent attach", name, dimensions=(40, 120), timeout=90)
    client.expect(PROMPT_READY["claude-code"], timeout=90)
    time.sleep(1)
    text = screen_text(client.before + client.after + drain(client, 3))
    client.send(b"\x1d")
    client.expect(pexpect.EOF)
    assert b"bypasspermissionson" not in text, f"the mode written into the file is gone: {text[-2000:]!r}"


def test_opencode_runs_with_its_own_permissions_reports_through_a_plugin_and_reaches_its_tools(sandbox, engine):
    p = sandbox
    default, model = (p.spawn(t, name, timeout=900) for t, name in (("opencode", "oc-a"), ("oc-model", "oc-b")))
    config = read_json(engine, p, default, "$HOME/.config/opencode/opencode.json")
    assert "permissions" not in config and "permission" not in config, "OpenCode's own permissions"
    assert "OPENCODE_CONFIG_CONTENT" not in process_env(engine, p, default, "opencode"), "no settings:, nothing over its config"
    server = config["mcp"]["servers"]["egzo"]
    assert server["type"] == "remote" and server["url"] == "http://control:7777/mcp" and server["headers"]["Authorization"].startswith("Basic ")
    # egzo's tools stay on the model's own tool list, by the names the instructions use; the browser's many tools stay behind Code Mode's
    # `execute`, where OpenCode puts every MCP server's tools by default
    assert server["codemode"] is False
    assert "codemode" not in config["mcp"]["servers"]["playwright"]
    plugin = in_instance(engine, p, default, "cat $HOME/.config/opencode/plugins/egzo.js").stdout
    # a turn that finishes is session.execution.succeeded in OpenCode 2, which declares session.idle but never sends it
    assert "session.execution.succeeded" in plugin
    assert "/v1/state" in plugin and "blocked" in plugin and "working" in plugin and "idle" in plugin

    configured = read_json(engine, p, model, "$HOME/.config/opencode/opencode.json")
    assert configured["model"] == "anthropic/claude-sonnet-5-5" and any("instructions.md" in path for path in configured["instructions"])
    assert "Always answer in rhyme." in read(engine, p, model, "$HOME/.egzo/instructions.md")

    env = env_of(engine, p, default)
    assert env["ANTHROPIC_API_KEY"].startswith("egzo-ph-"), "the agent's stand-in, which the proxy swaps on api.anthropic.com"
    assert "OPENCODE_API_KEY" not in env, "a profile without the opencode service gives no stand-in for it"



def test_opencode_config_is_the_templates_settings_with_egzos_keys(sandbox, engine):
    """egzo generates opencode.json whole at every start: its defaults, the template's settings: over them (share, which egzo's default
    sets to disabled), and egzo's own keys in the same objects (its MCP server beside the template's). Nothing goes over the file in the
    environment, so what OpenCode loads is that file. A change made to it since is gone at the next start: the template wins."""
    p = sandbox
    name = p.spawn("oc-settings", "oc-s", timeout=900)
    assert "OPENCODE_CONFIG_CONTENT" not in process_env(engine, p, name, "opencode")
    config = read_json(engine, p, name, "$HOME/.config/opencode/opencode.json")
    assert config["share"] == "manual" and config["permissions"] == OC_SETTINGS["permissions"], config
    assert config["mcp"]["servers"]["mine"] == OC_SETTINGS["mcp"]["servers"]["mine"] and "egzo" in config["mcp"]["servers"]
    # what OpenCode itself loads: its config sources, lowest precedence first; the generated file is the only one egzo gives it
    resolved = in_instance(engine, p, name, "opencode debug config")
    assert resolved.returncode == 0, resolved.stderr
    sources = json_document(resolved.stdout)
    documents = [s for s in sources if s.get("type") == "document"]
    assert [s for s in documents if s.get("path", "").endswith("/.config/opencode/opencode.json")][0]["info"]["share"] == "manual", sources
    assert not [s for s in documents if "path" not in s], f"no inline document over the file: {sources}"
    # OpenCode loads both servers. The TUI's service answers `opencode mcp list`; it lists its servers once it has connected them.
    deadline, servers = time.time() + 120, ""
    while time.time() < deadline:
        servers = in_instance(engine, p, name, "opencode mcp list").stdout
        if re.search(r"✓ egzo\s+connected", servers) and re.search(r"✓ mine\s+connected", servers):
            break
        time.sleep(3)
    assert re.search(r"✓ egzo\s+connected", servers) and re.search(r"✓ mine\s+connected", servers), servers
    # a change made in the file is reset at the next start
    changed = in_instance(engine, p, name, "f=$HOME/.config/opencode/opencode.json; jq '.share = \"auto\" | .theme = \"light\"' $f > /tmp/c && cat /tmp/c > $f")
    assert changed.returncode == 0, changed.stderr
    restart(engine, p, name, "opencode")
    again = read_json(engine, p, name, "$HOME/.config/opencode/opencode.json")
    assert again["share"] == "manual" and "theme" not in again, again


def test_pi_reaches_egzos_tools_and_the_browser_and_reports_through_its_extension(sandbox, engine):
    """pi's own MCP client connects to what egzo wrote in mcp.json (`pi mcp list` connects to every server and fails if one is not
    connected), egzo's tools stay on the model's tool list, and the extension reports pi's session start to control."""
    p = sandbox
    before = max((e["seq"] for e in events(p)), default=0)
    default, model = (p.spawn(t, name, timeout=900) for t, name in (("pi", "pi-a"), ("pi-model", "pi-b")))
    listed = in_instance(engine, p, default, "pi mcp list")
    assert listed.returncode == 0, f"pi connects to every server egzo gave it:\n{listed.stdout}{listed.stderr}"
    assert "list_messages" in listed.stdout and "browser_navigate" in listed.stdout, listed.stdout
    mcp = read_json(engine, p, default, "$HOME/.pi/agent/mcp.json")
    assert mcp["mcpServers"]["egzo"]["exposure"] == "direct", "egzo's tools stay on the model's own tool list, not behind codemode"
    wait_until(lambda: any(e["type"] == "state" and e.get("agent_name") == default and e["text"] == "idle" and e["seq"] > before
                           for e in events(p)), "pi's extension to report that its session started", 120,
               context=lambda: session_dump(engine, p, default))
    extension = in_instance(engine, p, default, "cat $HOME/.pi/agent/extensions/egzo.js").stdout
    assert "tool_call" not in extension, "pi has no approval prompts, and egzo adds none"
    told = read(engine, p, model, "$HOME/.egzo/instructions.md")
    assert "Always answer in rhyme." in told and "get_message" in told
    assert "EGZO_PERMISSIONS" not in env_of(engine, p, default)
    settings = read_json(engine, p, default, "$HOME/.pi/agent/settings.json")
    assert set(settings) <= PI_OWN_STATE, f"without settings: egzo writes no key into pi's settings.json: {settings}"


def test_pi_trusts_the_workspace_it_starts_in_and_reads_the_projects_own_settings(sandbox, engine):
    """A workspace with pi project settings (.pi/settings.json) makes pi ask whether to trust the project before it loads them. egzo's
    extension answers project_trust as pi's extension API has it ({trusted: "yes"}): no trust dialog, and the project's settings apply."""
    p = sandbox
    name = p.spawn("pi-mock", "pi-trust", timeout=900)
    project = "/home/agent/workspace/scratch/.pi"
    made = in_instance(engine, p, name, f"mkdir -p {project} && echo '{{\"defaultThinkingLevel\": \"high\"}}' > {project}/settings.json")
    assert made.returncode == 0, made.stderr
    try:
        p.ok("agent stop", name, timeout=300)
        p.ok("agent start", name, timeout=300)
        def footer():
            screen = read_screen(p, name)
            return screen if re.search(r"• high\b", screen) else None

        shown = wait_until(footer, "pi's footer to show the thinking level of the project's settings", 120, lambda: read_screen(p, name))
        assert "Always trust" not in shown and "not trusted" not in shown, shown
    finally:
        in_instance(engine, p, name, f"rm -rf {project}")


def test_pi_generates_its_settings_json_from_the_templates_settings_at_every_start(sandbox, engine):
    p = sandbox
    name = p.spawn("pi-settings", "pi-set", timeout=900)
    settings = read_json(engine, p, name, "$HOME/.pi/agent/settings.json")
    assert settings["defaultThinkingLevel"] == "high" and settings["retry"] == {"maxRetries": 5}, settings
    # a change saved there (from the TUI, or by anyone) lasts until the next start: the template wins
    in_instance(engine, p, name, "node -e \"const f=process.env.HOME+'/.pi/agent/settings.json';const fs=require('fs');"
                                 "const s=JSON.parse(fs.readFileSync(f));s.theme='light';s.defaultThinkingLevel='low';fs.writeFileSync(f,JSON.stringify(s))\"")
    p.ok("agent stop", name, timeout=300)
    p.ok("agent start", name, timeout=300)
    # the container is up before egzo has written the plan in it: wait for the file of this start, not the one the last run left
    def regenerated():
        try:
            settings = read_json(engine, p, name, "$HOME/.pi/agent/settings.json")
        except (AssertionError, ValueError):
            return None  # not there yet, or being written
        return settings if "theme" not in settings else None

    settings = wait_until(regenerated,
                          "settings.json to be generated again at the start", 180,
                          context=lambda: in_instance(engine, p, name, "cat $HOME/.pi/agent/settings.json").stdout)
    assert settings["defaultThinkingLevel"] == "high" and settings["retry"] == {"maxRetries": 5}, settings
    assert set(settings) - {"defaultThinkingLevel", "retry"} <= PI_OWN_STATE, settings
    # pi itself reads them: its footer names the model and the thinking level the settings chose
    wait_until(lambda: re.search(r"• high\b", read_screen(p, name)), "pi's footer to show the thinking level from the settings", 120,
               lambda: read_screen(p, name))


def test_claude_code_gets_its_stand_in_for_a_subscription_token_in_the_oauth_variable(sandbox, engine):
    name = sandbox.spawn("cc-oauth", timeout=900)
    env = env_of(engine, sandbox, name)
    assert env.get("CLAUDE_CODE_OAUTH_TOKEN"), "Claude Code reads a subscription token from CLAUDE_CODE_OAUTH_TOKEN"
    assert env["CLAUDE_CODE_OAUTH_TOKEN"].startswith("egzo-ph-") and env["CLAUDE_CODE_OAUTH_TOKEN"] != OAUTH_TOKEN
    assert "ANTHROPIC_API_KEY" not in env, "an API key placeholder would make Claude Code send x-api-key"
    assert OAUTH_TOKEN not in json.dumps(engine.instance(sandbox.name, name).raw["Config"])


def test_the_state_command_reports_a_state_and_never_blocks_or_fails_the_harness(sandbox, engine):
    p = sandbox
    name = p.spawn("emit", timeout=300)
    container = engine.instance(p.name, name).name
    ran = subprocess.run(
        engine.command("exec", "-i", container, "egzo", "state", "working", "--reason", "PreToolUse"),
        input='{"tool_name":"Bash"}', text=True, capture_output=True, env={**os.environ, **engine.env},
    )
    assert ran.returncode == 0, ran.stderr
    found = [e for e in events(p) if e["type"] == "state" and e["text"] == "working" and e.get("data", {}).get("reason") == "PreToolUse" and e.get("agent_name") == name]
    assert found

    start = time.time()
    broken = engine.exec(container, "sh", "-c", "EGZO_CONTROL_URL=http://127.0.0.1:9 egzo state idle </dev/null; echo exit=$?")
    assert "exit=0" in broken.stdout and time.time() - start < 6
    assert engine.exec(container, "egzo", "state", "nonsense").returncode != 0, "a state egzo does not know is rejected on the command line"


@pytest.mark.parametrize("harness", HARNESSES)
def test_the_real_tui_reports_idle_and_is_told_a_message_is_waiting(sandbox, engine, harness):
    """No model is called: the harness reports the typed line through its hook as soon as it is submitted. The line must reach the real TUI,
    be submitted, and name the message by its id and nothing else of it. The message is sent while the TUI starts: egzo types the line
    at the first moment it counts the TUI as ready, and a TUI that draws its prompt box before it takes a prompt loses it."""
    p = sandbox
    name = p.spawn(harness, f"{harness}-2", timeout=900)
    sent = p.ok("message send", name, "hello from the operator, TOP-SECRET-PAYLOAD").stdout.split()[1]

    def mine(kind):
        return [e for e in events(p) if e["type"] == kind and e.get("agent_name") == name]

    wait_until(lambda: any(row["text"] == "idle" for row in mine("activity")), "the harness to report that its session started", 120,
               context=lambda: session_dump(engine, p, name))

    def context():
        # the project's events in short, then this agent's in full (an announcement's attempt and deadline), its processes,
        # OpenCode's log and its screen: whether the line sits unsubmitted in the prompt box, or never reached it
        return "\n".join(f'{e["seq"]} {e["type"]} {e.get("text", "")}' for e in events(p)) + "\n" + session_dump(engine, p, name)

    wait_until(lambda: mine("announced"), "the message to be announced", 40, context=context)
    typed = wait_until(lambda: [e["data"]["prompt"] for e in mine("state") if e.get("data", {}).get("prompt")], "the TUI to submit the typed line", 40, context=context)
    assert typed[0] == f"check egzo message {sent} and handle the request for me."
    assert "TOP-SECRET-PAYLOAD" not in json.dumps(typed)


def start_model_stub(engine, project, name, command, *options):
    """Run the scripted model in the instance; its shell step runs `command`, in the background with the option `background`."""
    container = engine.instance(project.name, name).name
    copied = engine.put_file(container, FIXTURES / "model_stub.mjs", "/tmp/model_stub.mjs")
    assert copied.returncode == 0, copied.stderr
    engine.exec(container, "node", "/tmp/model_stub.mjs", str(STUB_PORT), STUB_LOG, command, *options, detach=True)
    wait_until(lambda: model_requests(engine, project, name) is not None, "the scripted model to listen", 20)


def model_requests(engine, project, name):
    """What the scripted model was asked, in order; None until it listens."""
    lines = in_instance(engine, project, name, f"cat {STUB_LOG} 2>/dev/null").stdout.splitlines()
    rows = [json.loads(line) for line in lines if line.strip()]
    if not any("listening" in row for row in rows):
        return None
    return [row for row in rows if "listening" not in row]


def point_pi_at_the_stub(engine, project, name):
    """Pi takes a provider's base URL from models.json, which egzo leaves alone; the scripted model stands in for Anthropic."""
    script = (
        "const fs=require('fs'),path=require('path');const dir=process.env.HOME+'/.pi/agent';fs.mkdirSync(dir,{recursive:true});"
        "const p=path.join(dir,'models.json');let c={};try{c=JSON.parse(fs.readFileSync(p))}catch{};"
        "c.providers={...(c.providers||{}),anthropic:{...(c.providers?.anthropic||{}),baseUrl:process.argv[1]}};"
        "fs.writeFileSync(p,JSON.stringify(c,null,2))"
    )
    done = engine.exec(engine.instance(project.name, name).name, "node", "-e", script, f"http://127.0.0.1:{STUB_PORT}/v1")
    assert done.returncode == 0, done.stderr
    project.ok("restart", name, timeout=300)
    assert read_json(engine, project, name, "$HOME/.pi/agent/models.json")["providers"]["anthropic"]["baseUrl"].endswith("/v1")


@pytest.mark.parametrize("harness", HARNESSES)
def test_a_scripted_model_drives_the_real_tui_through_a_shell_command_and_an_egzo_tool_with_no_prompt(sandbox, engine, harness):
    """The agent loop of the real harness, on a message: the model asks for a shell command and then for the egzo MCP tool list_messages,
    and the harness runs both without asking anyone (the template's settings: make it run unattended), reaches control's MCP server (its tools are offered to the model
    by name), sends the placeholder key egzo gave it, and reports working and then idle, never blocked. The browser's tools are left out:
    a harness may not have registered the browser's MCP server by its first turn; test_harness_happy_path.py's browser spec waits for them."""
    p = sandbox
    before = max((e["seq"] for e in events(p)), default=0)
    name = p.spawn(SCRIPTED[harness], f"{harness}-scripted", timeout=900)

    def mine(kind):
        return [e for e in events(p) if e["type"] == kind and e.get("agent_name") == name]

    def context():
        asked = model_requests(engine, p, name) or []
        seen = "\n".join(f'{e["seq"]} {e["type"]} {e.get("text", "")}' for e in events(p) if e.get("agent_name") == name)
        rows = [json.dumps({k: v for k, v in r.items() if k != "described"}) for r in asked]
        return "the model was asked:\n" + "\n".join(rows) + f"\nthe agent's events:\n{seen}"

    def started_after(seq):
        # The harness reports its session started as a state, idle, which is recorded even when its activity was already idle (after a restart).
        return any(e["type"] == "state" and e.get("agent_name") == name and e["text"] == "idle" and e["seq"] > seq for e in events(p))

    wait_until(lambda: started_after(before), "the harness to report that its session started", 120,
               context=lambda: session_dump(engine, p, name))
    if harness == "pi":
        before = max((e["seq"] for e in events(p)), default=0)
        point_pi_at_the_stub(engine, p, name)
        wait_until(lambda: started_after(before), "the harness to report that its session started after the restart", 120,
                   context=lambda: session_dump(engine, p, name))
    marker = "/home/agent/workspace/scratch/ran-by-the-model"
    start_model_stub(engine, p, name, f"touch {marker}")
    before = max((e["seq"] for e in events(p)), default=0)
    sent = p.ok("message send", name, "run the scripted check").stdout.split()[1]

    finished = wait_until(
        lambda: [r for r in (model_requests(engine, p, name) or []) if r.get("step") == 2],
        "the harness to come back to the model with the results of both tool calls", 180, context=context,
    )
    shell, egzo = finished[-1]["results"]
    assert not shell["is_error"], f"the shell command failed or was refused: {shell['content']}"
    assert in_instance(engine, p, name, f"test -f {marker}").returncode == 0, "the shell command ran in the workspace"
    assert not egzo["is_error"] and sent in egzo["content"], f"list_messages reached control and listed the message: {egzo['content']}"

    turns = [r for r in model_requests(engine, p, name) if r.get("step") is not None]
    offered = turns[0]["tools"]
    assert any(t.endswith("list_messages") for t in offered), f"the egzo MCP tools are offered to the model: {offered}"
    placeholder = env_of(engine, p, name)["ANTHROPIC_API_KEY"]
    assert {r["key"] for r in turns} == {placeholder}, "every call to the model carries the stand-in egzo gave the harness"
    assert {r["model"] for r in turns} == {"claude-sonnet-5-5"}, "the agent's turns ask for the template's model:"

    def turned_idle():
        after = [e for e in mine("state") if e["seq"] > before]
        working = [e["seq"] for e in after if e["text"] == "working"]
        return bool(working) and any(e["text"] == "idle" and e["seq"] > max(working) for e in after)

    wait_until(turned_idle, "the harness to report idle when its turn is over", 60, context=context)
    states = [e["text"] for e in mine("state") if e["seq"] > before]
    assert "working" in states, f"the harness reports working while it works: {states}"
    assert "blocked" not in states, f"nothing asked for a permission: {states}"


def reported(engine, project, name):
    """What control's newest status line says of an agent: what a hub reads."""
    control = next(c for c in engine.containers(project.name) if c.labels.get(f"{LABEL_PREFIX}service") == "control")
    lines = [json.loads(line) for line in engine.run("logs", control.name).stdout.splitlines() if line.strip()]
    return next((a for a in lines[-1]["agents"] if a["name"] == name), {}) if lines else {}


@pytest.mark.parametrize("harness", ["claude-code", "opencode"])
def test_an_idle_agent_shows_the_shell_it_left_running_until_it_ends_and_still_gets_its_messages(sandbox, engine, harness):
    """The harnesses that report background tasks (#550). The scripted model starts a shell in the background and ends its turn: the agent is
    idle, with that task. A message still reaches it, and the task is still there after the turn it starts. The task goes with the shell."""
    p = sandbox
    name = p.spawn(SCRIPTED[harness], f"{harness}-background", timeout=900)
    told = lambda: f"the newest status: {json.dumps(reported(engine, p, name))}\n" + session_dump(engine, p, name)
    wait_until(lambda: reported(engine, p, name).get("activity") == "idle", "the harness to report that its session started", 120, context=told)
    assert "background_tasks" not in reported(engine, p, name), "an agent with no task says nothing of tasks"
    finish = "/home/agent/finish-the-task"
    command = f"until test -f {finish}; do sleep 0.5; done"
    start_model_stub(engine, p, name, command, "background")

    def idle_with_the_task():
        status = reported(engine, p, name)
        return status.get("activity") == "idle" and status.get("background_tasks")

    def prompted(message):
        return any(message in e["data"]["prompt"] for e in events(p) if e["type"] == "state" and e.get("agent_name") == name and e.get("data", {}).get("prompt"))

    p.ok("message send", name, "run the scripted check")
    tasks = wait_until(idle_with_the_task, "the agent to be idle with its task", 120, context=told)
    assert len(tasks) == 1 and tasks[0]["type"] == "shell" and tasks[0]["text"] in (command, "Run the command the spec asked for"), tasks

    asked = len(model_requests(engine, p, name))
    second = p.ok("message send", name, "are you there?").stdout.split()[1]
    wait_until(lambda: prompted(second), "a message to reach the idle agent while its task runs", 90, context=told)
    wait_until(lambda: len(model_requests(engine, p, name)) > asked, "the turn the message starts", 60, context=told)
    assert wait_until(idle_with_the_task, "the agent to be idle with its task again", 60, context=told) == tasks

    assert in_instance(engine, p, name, f"touch {finish}").returncode == 0
    wait_until(lambda: (s := reported(engine, p, name)).get("activity") == "idle" and "background_tasks" not in s, "the task to go once its shell ended", 60, context=told)
