# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The browser every harness image carries: Chromium behind the Playwright MCP server, through the egress proxy.

A browser is a basic tool, so it is built into the stock harness images (`claude-code`, `opencode` and `pi` here) and registered with
the harness: no flavor of the image, no recipe. These specs drive it the way a harness does (they start the MCP server the harness configuration names and call its
tools) and let the real Chromium reach real HTTPS sites through the real proxy, with nothing configured in the client but the project's
egress profile. No model is called. The sites are the specs' own stand-in (sitekit.py) under the names example.com and httpbin.org, so
the specs need no public internet.

One project is up for the whole module, with the harnesses, their copies without a browser, and the profiles these specs browse with."""

import json
import re
import tempfile
import time
from pathlib import Path

import pytest

from sitekit import make_certificates, serving, upstream
from support import agent, spec

FIXTURES = Path(__file__).parent.parent / "fixtures"
HARNESSES = ["claude-code", "opencode", "pi"]
PASSWORD = 's3cr"t p&ss=w0rd+/%'
DEV_PAGE = "require('http').createServer((q, r) => r.end('<title>dev</title><h1>local dev page</h1>')).listen(8123)"
# the files egzo generates whole at every start with the harness's MCP servers: Claude Code's is given with --mcp-config
CONFIG_FILE = {"claude-code": "$HOME/.egzo/claude-mcp.json", "opencode": "$HOME/.config/opencode/opencode.json", "pi": "$HOME/.pi/agent/mcp.json"}
# the harness's own process, and the key of its MCP servers in that file
PROCESS = {"claude-code": "claude", "opencode": "opencode", "pi": "pi"}
SERVERS_KEY = {"claude-code": "mcpServers", "opencode": "mcp.servers", "pi": "mcpServers"}
OTHER_ENTRY = {
    "claude-code": {"type": "stdio", "command": "npx", "args": ["@playwright/mcp@latest", "--headless"], "env": {"A": "1"}},
    "opencode": {"type": "local", "command": ["npx", "@playwright/mcp"], "disabled": True},
    "pi": {"command": "npx", "args": ["@playwright/mcp@latest", "--headless"], "env": {"A": "1"}},
}
PROVIDERS = {"anthropic": {"type": "anthropic", "credential": "env/ANTHROPIC_API_KEY"}}
MODEL_API = {"allow": ["platform.claude.com"]}


def without_browser(engine, base):
    """A copy of a stock harness image from which the browser server is taken away."""
    has_browser = engine.run("run", "--rm", "--entrypoint", "sh", base, "-c", "command -v playwright-mcp")
    assert has_browser.returncode == 0, "the stock image must carry the browser for this spec to take it away"
    derived = f"{base}-nobrowser"
    with tempfile.TemporaryDirectory() as context:
        (Path(context) / "Dockerfile").write_text(f'FROM {base}\nUSER root\nRUN rm -f "$(command -v playwright-mcp)"\n')
        built = engine.run("build", "-t", derived, context)
    assert built.returncode == 0, built.stderr[-2000:]
    return derived


@pytest.fixture(scope="module")
def sandbox(shared_project, engine, egzo):
    p = shared_project
    p.env.update(ANTHROPIC_API_KEY="sk-ant-egzo-spec-not-a-real-key-0000000000", DEPLOY_TOKEN=PASSWORD)
    make_certificates(p.root)
    images = {name: engine.harness_image(name, egzo.binary) for name in HARNESSES}
    agents = {name: agent(harness=name, image=image, provider="anthropic", egress="example") for name, image in images.items()}
    agents |= {f"{name}-bare": agent(harness=name, image=without_browser(engine, image), provider="anthropic", egress="example") for name, image in images.items()}
    agents["wild"] = agent(harness="claude-code", image=images["claude-code"], provider="anthropic", egress="wild")
    agents["login"] = agent(harness="claude-code", image=images["claude-code"], provider="anthropic", egress="login")
    p.up(
        spec(
            proxy=upstream(),
            providers=PROVIDERS,
            egress={
                "example": {**MODEL_API, "allow": [*MODEL_API["allow"], "example.com"]},
                "wild": {**MODEL_API, "services": {"browse": {"hosts": ["*"], "inspect": True}}},
                "login": {**MODEL_API, "services": {"login": {"hosts": ["httpbin.org"], "credential": "env/DEPLOY_TOKEN", "placeholder": "SITE_PASSWORD",
                                                         "fields": ["custtel"]}}},
            },
            agents=agents,
        ),
        timeout=900,
    )
    with serving(engine, p):
        yield p


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox):
    sandbox.retire()
    yield


def servers_of(engine, project, name, harness):
    read = engine.exec(engine.instance(project.name, name).name, "sh", "-c", f"cat {CONFIG_FILE[harness]}")
    assert read.returncode == 0, read.stderr
    config = json.loads(read.stdout)
    for key in SERVERS_KEY[harness].split("."):
        config = config[key]
    return config


def launch_command(server):
    """What a harness runs for a stdio MCP server: its command (a string and arguments, or one list) and its environment."""
    command = server["command"]
    command = [command, *server.get("args", [])] if isinstance(command, str) else list(command)
    environment = server.get("env") or server.get("environment") or {}
    return ["env", *[f"{key}={value}" for key, value in environment.items()], *command] if environment else command


def call_tools(engine, project, name, harness, calls):
    """Start the `playwright` server the harness is configured with, run the calls, return what each one answered.
    With no calls, the names of the tools the server offers."""
    container = engine.instance(project.name, name).name
    server = servers_of(engine, project, name, harness)["playwright"]
    copied = engine.put_file(container, FIXTURES / "mcp_client.mjs", "/tmp/mcp_client.mjs")
    assert copied.returncode == 0, copied.stderr
    ran = engine.exec(container, "node", "/tmp/mcp_client.mjs", json.dumps(launch_command(server)), json.dumps(calls))
    assert ran.returncode == 0, ran.stderr
    return json.loads(ran.stdout)


def network_report(engine, project, name, since):
    """What can make Chromium give up a navigation with net::ERR_NETWORK_CHANGED: the agent's addresses, links and resolver files as
    it sees them, the engine's events since just before the spawn, and who is on the agent's networks. Built only when a spec fails."""
    try:
        return _network_report(engine, project, name, since)
    except Exception as error:  # a report that cannot be made must not hide the failure it explains
        return f"(no network report: {error!r})"


def _network_report(engine, project, name, since):
    container = engine.instance(project.name, name).name
    inside = engine.exec(container, "sh", "-c",
                         "date -u +%FT%T.%N; (ip -o addr || cat /proc/net/if_inet6) 2>&1; (ip -o link || ls /sys/class/net) 2>&1; "
                         "stat -c '%n %y' /etc/hosts /etc/resolv.conf; echo '--- /etc/hosts'; cat /etc/hosts; echo '--- /etc/resolv.conf'; "
                         "cat /etc/resolv.conf")
    events = engine.run("events", "--since", str(since), "--until", str(int(time.time()) + 1),
                        "--format", "{{json .}}", timeout=30)
    networks = engine.run("inspect", "--format", "{{range $net, $_ := .NetworkSettings.Networks}}{{$net}} {{end}}", container)
    report = [f"--- inside {container}:", inside.stdout + inside.stderr,
              f"--- {engine.cli} events since {since} (before the spawn), now {time.time():.0f}:", (events.stdout + events.stderr)[-12000:],
              f"--- {engine.cli} ps:", engine.run("ps", "-a", "--format", "{{.Names}} {{.Status}}").stdout]
    for net in networks.stdout.split():
        members = engine.run("network", "inspect", net, "--format", "{{json .}}")
        report += [f"--- network {net}:", members.stdout[-4000:] + members.stderr]
    return "\n".join(report)


def navigate(url):
    return {"name": "browser_navigate", "arguments": {"url": url}}


def evaluate(function):
    return {"name": "browser_evaluate", "arguments": {"function": function}}


def audit(project, host, agent_name):
    events = [json.loads(line) for line in project.ok("proxy log --agent", agent_name).stdout.splitlines() if line.startswith("{")]
    return [e for e in events if e.get("host") == host]


def proxy_events(project):
    """The whole audit trail, authenticated or not."""
    return [json.loads(line) for line in project.ok("proxy log").stdout.splitlines() if line.startswith("{")]


def set_server(engine, project, name, harness, entry):
    """Write the `playwright` entry into the harness configuration, for the restart that follows to find. The harness is frozen first, and
    stays so until that restart kills it, so it writes nothing over the edit."""
    container = engine.instance(project.name, name).name
    frozen = engine.exec(container, "pkill", "-STOP", "-x", PROCESS[harness])
    assert frozen.returncode == 0, "the harness is not running"
    key = SERVERS_KEY[harness]
    script = (
        "const fs=require('fs');const p=process.argv[1].replace('$HOME',process.env.HOME);const c=JSON.parse(fs.readFileSync(p));"
        f"c.{key}[process.argv[2]]=JSON.parse(process.argv[3]);fs.writeFileSync(p,JSON.stringify(c))"
    )
    done = engine.exec(container, "node", "-e", script, CONFIG_FILE[harness], "playwright", json.dumps(entry))
    assert done.returncode == 0, done.stderr


def restarted(engine, project, name, harness):
    """Restart the instance and wait until its harness is running again, so its configuration has been written."""
    project.ok("restart", name)
    for _ in range(60):
        if engine.exec(engine.instance(project.name, name).name, "pgrep", "-x", PROCESS[harness]).returncode == 0:
            return
        time.sleep(0.5)
    pytest.fail("the harness did not come back")


@pytest.mark.parametrize("harness", HARNESSES)
def test_the_browser_is_part_of_the_image_registered_with_the_harness_and_browses_only_what_the_profile_allows(sandbox, engine, harness):
    p = sandbox
    name = p.spawn(harness, timeout=900)
    container = engine.instance(p.name, name).name
    for tool in ("playwright-mcp", "certutil"):
        assert engine.exec(container, "sh", "-c", f"command -v {tool}").returncode == 0, f"{tool} is missing"
    servers = servers_of(engine, p, name, harness)
    assert "egzo" in servers and "playwright" in servers
    assert {"browser_navigate", "browser_evaluate", "browser_snapshot"} <= set(call_tools(engine, p, name, harness, []))

    # browsing: what the profile allows and nothing else; the agent's own localhost never goes through the proxy
    engine.exec(container, "node", "-e", DEV_PAGE, detach=True)
    for _ in range(20):
        served = engine.exec(container, "curl", "-sS", "--noproxy", "*", "http://localhost:8123/")
        if served.returncode == 0:
            break
        time.sleep(0.5)
    assert "local dev page" in served.stdout, served.stderr
    # a file in the container opens as file://: the browser sees what the agent can read, nothing of the host's
    written = engine.exec(container, "sh", "-c", "echo '<title>local file</title>' > /tmp/egzo-local.html")
    assert written.returncode == 0, written.stderr
    before = len(proxy_events(p))
    allowed, local, opened, refused = call_tools(  # the refused one last: a failed page interrupts the next navigation
        engine, p, name, harness,
        [navigate("https://example.com/"), navigate("http://localhost:8123/"), navigate("file:///tmp/egzo-local.html"), navigate("https://example.org/")],
    )
    assert "Page Title: local file" in opened["text"], opened["text"]
    # everything the browser sent, Chromium's own background requests included, reached the proxy with the agent's credentials:
    # nothing from the agent's container was left at the challenge, and the proxy knows the browser by what it says it is
    addresses = {n["IPAddress"] for n in engine.instance(p.name, name).raw["NetworkSettings"]["Networks"].values()}
    instance_id = engine.instance(p.name, name).labels["ai.egzo.instance-id"]
    from_agent = [e for e in proxy_events(p)[before:] if e.get("client") in addresses]
    assert from_agent and not [e for e in from_agent if e.get("agent_id") != instance_id], [e for e in from_agent if e.get("agent_id") != instance_id][:3]
    assert all("Chrome/" in e["user_agent"] and e["claimed_agent_id"] == instance_id for e in audit(p, "example.com", name))
    assert "Page Title: Example Domain" in allowed["text"] and "Page Title: dev" in local["text"] and "net::ERR_" in refused["text"]
    # Chromium sent Encrypted Client Hello and the proxy answered it: nothing was refused for that, nothing was logged per request, and what
    # never went through the proxy (localhost) is not in its log
    assert [e for e in audit(p, "example.com", name) if e.get("mode") == "intercept" and e["reason"]["code"] == "ech"]
    assert not [e for e in audit(p, "example.com", name) if e.get("decision") == "deny" or e["event"] == "request"]
    assert [e for e in audit(p, "example.org", name) if e.get("decision") == "deny" and e["reason"]["code"] == "not-in-profile"]
    assert audit(p, "localhost", name) == []
    found = engine.exec(container, "sh", "-c", "find / \\( -path /proc -o -path /sys \\) -prune -o -name .playwright-mcp -print 2>/dev/null")
    assert found.stdout.strip() == "" and ".playwright-mcp" not in json.dumps([allowed, refused, local, opened]), "the browser leaves nothing where the agent works"

    # the file is generated whole at every start: whatever was written there since, egzo's browser server is what the next start writes
    registered = servers["playwright"]
    set_server(engine, p, name, harness, OTHER_ENTRY[harness])
    restarted(engine, p, name, harness)
    assert servers_of(engine, p, name, harness)["playwright"] == registered and "egzo" in servers_of(engine, p, name, harness)

    # an image without a browser is not given a server that cannot start
    bare = p.spawn(f"{harness}-bare", timeout=900)
    bare_servers = servers_of(engine, p, bare, harness)
    assert "egzo" in bare_servers and "playwright" not in bare_servers


def test_with_everything_audited_the_pages_the_browser_loads_are_logged_and_a_password_typed_in_a_form_is_the_placeholder(sandbox, engine):
    """The placeholder typed in a form is swapped in the field its service names (custtel stands for the password box), and only there:
    the same text typed in a field the site echoes back (custname, as a user name box) reaches the site as it was typed. The harness only
names the browser's server (the spec above covers that for each one): the swap is the proxy's, so one harness's server stands for all."""
    p = sandbox
    since = int(time.time())
    wild = p.spawn("wild", timeout=900)
    (page,) = call_tools(engine, p, wild, "claude-code", [navigate("https://example.com/")])
    assert "Page Title: Example Domain" in page["text"], network_report(engine, p, wild, since)
    requests = [e for e in audit(p, "example.com", wild) if e["event"] == "request"]
    assert any(r["method"] == "GET" and r["path"] == "/" and r["status"] == 200 for r in requests)
    assert not [e for e in audit(p, "example.com", wild) if e.get("decision") == "deny" or e.get("mode") == "intercept"]

    login = p.spawn("login", timeout=900)
    container = engine.instance(p.name, login).name
    placeholder = engine.exec(container, "printenv", "SITE_PASSWORD").stdout.strip()
    assert re.fullmatch(r"egzo-ph-[0-9a-f]{32}", placeholder)
    fill = (f"() => {{ document.querySelector('input[name=custname]').value = '{placeholder}'; "
            f"document.querySelector('input[name=custtel]').value = '{placeholder}'; document.querySelector('form').submit(); }}")
    results = call_tools(
        engine, p, login, "claude-code",
        [
            navigate("https://httpbin.org/forms/post"),
            evaluate(fill),
            {"name": "browser_wait_for", "arguments": {"text": "custname", "time": 30}},  # the echoed form, once the POST has come back
            evaluate("() => JSON.parse(document.body.innerText).form.custtel"),
            evaluate("() => JSON.parse(document.body.innerText).form.custname"),
        ],
    )
    assert not results[2].get("isError"), results[2]
    assert json.dumps(PASSWORD)[1:-1] in results[-2]["text"], results[-2]
    assert placeholder in results[-1]["text"] and json.dumps(PASSWORD)[1:-1] not in results[-1]["text"], results[-1]
    assert PASSWORD not in json.dumps(engine.instance(p.name, login).raw) and PASSWORD not in engine.exec(container, "env").stdout
