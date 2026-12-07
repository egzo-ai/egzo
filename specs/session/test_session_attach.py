# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""`egzo agent attach` and the session backend: the terminal of a harness, untouched.

The session backend is egzo's pty holder (`egzo agent run`): it runs the harness TUI on a terminal inside the agent container and lets any
number of clients attach with a raw pass-through. These specs run it against a stand-in TUI (fixtures/fake-tui.sh, with a mode for each
thing to observe) so every row of the fidelity matrix can be observed exactly. A regression in the P0 rows is a release blocker.

One project is up for the whole module, with a template for each mode of the stand-in; a spec spawns the instances it needs."""

import base64
import hashlib
import os
import time

import pexpect
import pytest

from support import agent, custom, spec

CTRL_RIGHT_BRACKET = "\x1d"
MODES = ["cat", "resize", "env", "sigint", "lines", "emit", "draw", "modes", "modes-old", "exit"]


@pytest.fixture(scope="module")
def sandbox(shared_project, engine, egzo):
    image = engine.session_image(egzo.binary)
    templates = {mode: agent(harness="custom", image=image, env={"FAKE_TUI": mode}) for mode in MODES}
    templates["plain"] = custom(engine.agent_image())
    shared_project.up(spec(agents=templates))
    return shared_project


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox):
    sandbox.retire()
    yield


def detach(client):
    client.send(CTRL_RIGHT_BRACKET)
    client.expect(pexpect.EOF)
    client.close()
    return client.exitstatus


def test_attach_passes_every_key_byte_a_large_paste_and_nothing_else_and_detaches_leaving_the_program_running(sandbox):
    p = sandbox
    name = p.spawn("cat")
    client = p.pty("agent attach", name)
    client.expect(b"READY")
    client.send(b"hello there")
    client.expect(b"hello there")
    output = client.before + client.after
    for forbidden in (b"\x1b[?1049", b"\x1b[?47", b"\x1b[2J", b"\x1b[?1000", b"\x1b[?2004"):
        assert forbidden not in output, f"the session adds nothing to the screen: {forbidden!r}"

    # Shift+Enter (ESC CR), arrows, Ctrl keys, Alt keys, Tab, Backspace: raw bytes both ways
    sent = bytes(b for b in range(1, 256) if b != 0x1D)  # everything but the detach key
    for start in range(0, len(sent), 16):
        chunk = sent[start : start + 16]
        client.send(chunk)
        seen = b""
        while seen != chunk:
            seen += client.read_nonblocking(len(chunk) - len(seen), timeout=10)
            assert chunk.startswith(seen), f"bytes changed on the way: sent {chunk!r}, got {seen!r}"

    payload = b"\x1b[200~" + b"".join(b"pasted line %05d\r" % i for i in range(6000)) + b"\x1b[201~"
    client.send(payload)
    received = b""
    deadline = time.time() + 60
    while len(received) < len(payload) and time.time() < deadline:
        try:
            received += client.read_nonblocking(65536, timeout=5)
        except pexpect.TIMEOUT:
            pass
    assert hashlib.sha256(received).hexdigest() == hashlib.sha256(payload).hexdigest(), "a large bracketed paste arrives intact"
    assert detach(client) == 0
    assert p.ps()[name]["STATE"] == "running", "the detach key leaves the program running"


def test_clients_share_a_session_a_custom_detach_key_works_and_an_observer_types_nothing(sandbox):
    p = sandbox
    name = p.spawn("cat")
    one, two = p.pty("agent attach", name), p.pty("agent attach", name)
    one.expect(b"READY")
    two.expect(b"READY")
    one.send(b"from-one")
    one.expect(b"from-one")
    two.expect(b"from-one")
    two.send(b"from-two")
    one.expect(b"from-two")
    observer = p.pty("agent attach --read-only", name)
    observer.expect(b"READY")
    observer.send(b"ignored-input")
    one.send(b"real-input")
    observer.expect(b"real-input")
    one.expect(b"real-input")
    assert b"ignored-input" not in (one.before + one.after)
    detach(observer)
    detach(two)
    detach(one)

    custom_key = p.pty("agent attach --detach-keys ctrl-q", name)
    custom_key.expect(b"READY")
    custom_key.send(b"\x1d")  # no longer the detach key: it goes to the program
    custom_key.expect(b"\x1d")
    custom_key.send(b"\x11")
    custom_key.expect(pexpect.EOF)
    custom_key.close()
    assert custom_key.exitstatus == 0


def test_the_window_size_reaches_the_program_and_a_reattach_repaints_at_the_new_size(sandbox):
    p = sandbox
    sized = p.spawn("resize")
    client = p.pty("agent attach", sized, dimensions=(30, 100))
    client.expect(rb"READY size:24 80")  # what it printed before anyone attached
    client.expect(rb"size:30 100")  # then the size of this terminal
    client.setwinsize(45, 160)
    client.expect(rb"size:45 160")
    detach(client)

    drawn = p.spawn("draw")
    first = p.pty("agent attach", drawn, dimensions=(24, 80))
    first.expect(rb"FRAME:\d+")
    detach(first)
    second = p.pty("agent attach", drawn, dimensions=(30, 100))
    second.expect(rb"FRAME:\d+ size:30 100")  # a fresh frame at the new size, not stale bytes
    detach(second)


def test_end_of_input_typed_at_the_start_of_a_line_reaches_the_program(sandbox, engine, request):
    if engine.gvisor:  # docs/gvisor.md, "Known differences"
        request.applymarker(pytest.mark.xfail(strict=True, reason="gVisor does not give a program end of input from Ctrl-D on a pty a Go program made"))
    p = sandbox
    eof = p.pty("agent attach", p.spawn("lines"))
    eof.expect(b"READY")
    eof.send(b"\x04")  # end of input at the start of a line
    eof.expect(b"eof-seen")
    detach(eof)


def test_the_program_gets_a_truecolor_terminal_its_signals_and_the_modes_it_set_are_reset_on_detach(sandbox):
    p = sandbox
    environment = p.pty("agent attach", p.spawn("env"))
    environment.expect(rb"READY TERM=xterm-256color COLORTERM=truecolor")
    detach(environment)

    sigint = p.pty("agent attach", p.spawn("sigint"))
    sigint.expect(b"READY")
    sigint.send(b"\x03")
    sigint.expect(b"got-int")
    sigint.send(b"\x03")
    sigint.expect(b"got-int")  # twice: the attach client is still there
    detach(sigint)

    # a TUI that enabled mouse tracking, bracketed paste or focus events cannot reset them once the user has detached
    modes = p.pty("agent attach", p.spawn("modes"))
    modes.expect(b"READY")
    modes.send(CTRL_RIGHT_BRACKET)
    modes.expect(pexpect.EOF)
    tail = modes.before
    modes.close()
    for off in (b"\x1b[?1000l", b"\x1b[?1006l", b"\x1b[?2004l", b"\x1b[?1004l", b"\x1b[?25h"):
        assert off in tail, f"{off!r} missing after detach: {tail!r}"

    # ... and a client that attaches later, after the program has written more than the history holds, is put in those modes: it
    # is told what the program turned on when it started, so a browser terminal sends the mouse to the program instead of selecting
    old = p.spawn("modes-old")
    early = p.pty("agent attach", old)
    early.expect(b"READY", timeout=60)
    detach(early)
    late = p.pty("agent attach", old)
    late.expect(b"READY", timeout=60)
    late.expect(rb"\x1b\[\?1000h\x1b\[\?1006h\x1b\[\?2004h", timeout=10)
    detach(late)

    # when the program exits, attach exits and the instance is exited
    lines = p.spawn("lines")
    client = p.pty("agent attach", lines)
    client.expect(b"READY")
    p.sh(f"exec {lines} -- sh -c", "pkill -9 -f '^/bin/sh /usr/local/bin/fake-tui'")
    client.expect(pexpect.EOF, timeout=30)
    client.close()
    exited = lambda: p.ps()[lines]["STATE"] == "exited"
    deadline = time.time() + 30  # the client ends when the program does; the engine may report it a moment later
    while not exited() and time.time() < deadline:
        time.sleep(0.5)
    assert exited()


def test_attach_ends_every_time_the_program_is_killed(sandbox):
    """The program and its container end together. Attach ends with them every time, whichever the engine reports first
    (on Kata the exec's end could come after the container's, and the attach stayed open for good)."""
    p = sandbox
    for _ in range(4):
        name = p.spawn("lines")
        client = p.pty("agent attach", name)
        client.expect(b"READY")
        p.sh(f"exec {name} -- sh -c", "pkill -9 -f '^/bin/sh /usr/local/bin/fake-tui'")
        client.expect(pexpect.EOF, timeout=15)
        client.close()
        p.ok("agent rm --force", name)


def test_escape_sequences_pass_through_and_a_clipboard_write_reaches_the_clients_attached_but_is_not_replayed_to_a_later_one(sandbox):
    """A client that attaches gets what the program wrote last, so the screen is not blank. A clipboard write (OSC 52) in it is
    something the program did, not part of the screen: replayed, it would copy stale text again on every attach, in a terminal or a
    browser. What the program writes while a client is attached reaches it whole, the clipboard write included."""
    p = sandbox
    emit = p.pty("agent attach", p.spawn("emit"))
    emit.expect(rb"wide:\xe4\xbd\xa0\xe5\xa5\xbd\xf0\x9f\x98\x80")  # the program wrote it before anyone attached
    history = emit.before
    assert b"\x1b]8;;http://example.test/\x07link\x1b]8;;\x07" in history  # OSC 8 hyperlink
    assert b"\x1b[38;2;1;2;3mtruecolor" in history  # 24-bit colour
    assert b"\x1b]52;" not in history, "a clipboard write the program made before the client attached is not replayed"

    emit.send(b"again\r")
    emit.expect(rb"wide:\xe4\xbd\xa0\xe5\xa5\xbd\xf0\x9f\x98\x80")
    live = emit.before
    assert b"\x1b]52;c;" + base64.b64encode(b"hello") + b"\x07" in live  # OSC 52 clipboard, while attached
    assert b"\x1b]8;;http://example.test/\x07link\x1b]8;;\x07" in live
    detach(emit)


def test_attach_is_refused_without_a_terminal_for_an_unknown_agent_and_for_an_agent_without_a_session_and_a_program_that_exits_at_once_fails_spawn(sandbox):
    p = sandbox
    name = p.spawn("cat")
    result = p.sh("agent attach", name, input="")
    assert result.returncode != 0 and "terminal" in result.stderr

    unknown = p.pty("agent attach", "nobody")
    unknown.expect(pexpect.EOF)
    unknown.close()
    assert unknown.exitstatus != 0 and b"nobody" in unknown.before and name.encode() in unknown.before, "it names the known ones"

    plain = p.spawn("plain")
    sessionless = p.pty("agent attach", plain)
    sessionless.expect(pexpect.EOF)
    sessionless.close()
    assert sessionless.exitstatus != 0 and b"session" in sessionless.before

    exits = p.sh("agent spawn exit", timeout=300)
    assert exits.returncode != 0 and "code 3" in exits.stderr and "bye" in exits.stderr
