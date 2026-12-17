# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Secrets and the proxy: the agent holds its own random stand-in, never the secret, and the proxy swaps the stand-in for the secret on
its way out, only on that agent's requests and only where the service says; a request without it gets no credential; nothing a secret
touches is recorded; and what happens to all of it when the secret is rotated, missing or refused. The specs of the swap read what
arrived from httpbin.org and httpbingo.org, which echo what they receive: the specs' own stand-ins (sitekit.py), reached through the proxy
under those names, so no internet is needed. One project is up for the whole module for the first specs; the last, which changes the
policy and the secrets, has its own."""

import base64
import json
import re

import pytest

from proxykit import ECHO, SECRET, SITE_SECRET, Probe, document
from sitekit import make_certificates, serving, upstream
from support import FakePass, anthropic_profile, custom, spec

PLACEHOLDER = re.compile(r"egzo-ph-[0-9a-f]{32}")


@pytest.fixture(scope="module")
def sandbox(shared_project, engine):
    shared_project.env.update({"DEPLOY_TOKEN": SECRET, "SITE_SECRET": SITE_SECRET})
    make_certificates(shared_project.root)
    shared_project.up(document(engine.agent_image(), "echo", "paths", "basic", "login", "plain", sites=True))
    with serving(engine, shared_project):
        yield shared_project


@pytest.fixture(scope="module")
def probe(sandbox, engine):
    return Probe(engine, sandbox)


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox):
    sandbox.retire()
    yield


def nothing_of_it_is_recorded(sandbox, engine, probe, secret, name):
    assert secret not in engine.exec(probe.container(name).name, "env").stdout
    for resource in engine.resources(sandbox.name):
        assert secret not in json.dumps(resource.raw), f"{resource.kind} {resource.name}"
    assert secret not in probe.proxy_log()


def echoed_header(probe, name, script, header="X-Egzo-Secret"):
    """The value of header that httpbin.org received from a request the instance made with curl arguments script."""
    echoed = probe.shell(name, script + " https://httpbin.org/headers")
    assert echoed.returncode == 0, echoed.stderr
    return json.loads(echoed.stdout)["headers"].get(header)


@pytest.mark.smoke
def test_the_proxy_swaps_the_agents_stand_in_for_the_credential_and_a_request_without_it_gets_none(sandbox, engine, probe):
    name = sandbox.spawn("echo")
    stand_in = probe.env(name)["DEPLOY_KEY"]
    assert PLACEHOLDER.fullmatch(stand_in), "the agent holds a random stand-in, never the secret"
    assert echoed_header(probe, name, '-H "X-Egzo-Secret: $DEPLOY_KEY"') == SECRET
    # what any other code the agent runs sends, a script or a container that only has the proxy's address: nothing is added
    assert echoed_header(probe, name, "") is None, "a request without the stand-in gets no credential"
    assert echoed_header(probe, name, '-H "X-Egzo-Secret: forged"') == "forged", "it goes on as it was sent"
    assert SECRET not in json.dumps(probe.container(name).raw)
    nothing_of_it_is_recorded(sandbox, engine, probe, SECRET, name)

    basic = sandbox.spawn("basic")  # what git over HTTPS sends: the stand-in as the password of a Basic credential, which the proxy re-encodes
    sent = echoed_header(probe, basic, '-u "x-access-token:$DEPLOY_KEY"', "Authorization")
    assert sent == "Basic " + base64.b64encode(f"x-access-token:{SECRET}".encode()).decode()
    assert echoed_header(probe, basic, '-u "x-access-token:something-else"', "Authorization") == "Basic " + base64.b64encode(b"x-access-token:something-else").decode()
    assert SECRET not in engine.exec(probe.container(basic).name, "env").stdout


def test_an_agents_stand_in_is_its_own_and_gets_nothing_through_another_agent(sandbox, probe):
    first, second = sandbox.spawn("echo"), sandbox.spawn("echo")
    mine, theirs = probe.env(first)["DEPLOY_KEY"], probe.env(second)["DEPLOY_KEY"]
    assert mine != theirs, "every instance has a stand-in of its own"
    assert echoed_header(probe, second, f'-H "X-Egzo-Secret: {mine}"') == mine, "another agent's stand-in is a meaningless string"
    assert echoed_header(probe, second, '-H "X-Egzo-Secret: $DEPLOY_KEY"') == SECRET


def test_a_service_limited_to_paths_swaps_only_under_them_and_refuses_a_path_that_could_climb_out(sandbox, engine, probe):
    """httpbin.org/anything/<path> echoes any path: the website and the API on one host, the API under /anything/api/."""
    name = sandbox.spawn("paths")

    stand_in = probe.env(name)["DEPLOY_KEY"]

    def sent(path, header=stand_in):
        echoed = probe.curl(name, "--path-as-is", "-H", f"X-Egzo-Secret: {header}", f"https://httpbin.org{path}")
        assert echoed.returncode == 0, echoed.stderr
        return json.loads(echoed.stdout)["headers"].get("X-Egzo-Secret")

    assert sent("/anything/api/v1/models") == SECRET
    assert sent("/anything/api/") == SECRET
    assert sent("/anything/console/config") == stand_in, "the host is allowed, the secret stays home"
    assert sent("/anything/apix") == stand_in, "a prefix matches whole segments"
    assert sent("/anything/console", "the-agents-own") == "the-agents-own", "a header the agent sends outside the paths is its own"
    assert sent("/anything/api/v1", "forged") == "forged"
    # what APIs send: an escaped slash in a name (GitLab's group%2Fproject), a space, a colon (Google's :generateContent)
    for legitimate in ("/anything/api/projects/group%2Fproject", "/anything/api/files/my%20file.md", "/anything/api/models/m:generateContent"):
        assert sent(legitimate) == SECRET, legitimate

    climbing = (
        "/anything/api/../console", "/anything/api/%2e%2e/console", "/anything/api/%2E%2E%2Fconsole", "/anything/api/..%5cconsole",
        "/anything/api/..\\console", "/anything/api/..;/console", "/anything/api/..%20/console",
        # what no API sends either: a character that needs no escape escaped, an escape escaped, a byte outside ASCII
        "/anything/%61pi/v1", "/anything/api/%252e%252e/console", "/anything/api/%EF%BC%8E%EF%BC%8E/console", "/anything/api/x%00",
    )
    for path in climbing:
        refused = probe.curl(name, "--path-as-is", "-o", "/dev/null", "-w", "%{http_code}", f"https://httpbin.org{path}")
        assert refused.stdout == "400", f"{path}: {refused.stdout} {refused.stderr}"
    requests = probe.requests_to("httpbin.org", agent=name)
    denied = [e for e in requests if e["decision"] == "deny"]
    assert len(denied) == len(climbing) and {e["reason"]["code"] for e in denied} == {"path"}, denied
    assert not any("substituted" in e for e in denied)
    nothing_of_it_is_recorded(sandbox, engine, probe, SECRET, name)


def test_the_audit_says_of_each_request_whether_the_credential_went_with_it_and_why_not(sandbox, probe):
    """The connection names the service; each request names the service whose stand-in the proxy swapped, or says why it swapped none."""
    name = sandbox.spawn("paths")
    stand_in = probe.env(name)["DEPLOY_KEY"]
    for path in ("/anything/api/v1", "/anything/console", "/anything/api/projects/group%2Fproject"):
        assert probe.curl(name, "--path-as-is", "-H", f"X-Egzo-Secret: {stand_in}", f"https://httpbin.org{path}").returncode == 0

    events = probe.audit(agent=name, host="httpbin.org")
    connects = [e for e in events if e["event"] == "connect"]
    assert connects and all(e["mode"] == "inject" and e["service"] == "echo" for e in connects), connects
    allowed = {e["path"]: e for e in events if e["event"] == "request" and e["decision"] == "allow"}
    assert allowed["/anything/api/v1"]["substituted"] == ["echo"] and "reason" not in allowed["/anything/api/v1"]
    outside = allowed["/anything/console"]
    assert "substituted" not in outside and outside["reason"]["code"] == "outside-paths" and "echo" in outside["reason"]["text"]
    escaped = allowed["/anything/api/projects/group/project"]
    assert escaped["substituted"] == ["echo"] and escaped["raw_path"] == "/anything/api/projects/group%2Fproject", "what went on the wire"

    unlimited = sandbox.spawn("echo")
    probe.shell(unlimited, '-H "X-Egzo-Secret: $DEPLOY_KEY" https://httpbin.org/headers')
    probe.curl(unlimited, "https://httpbin.org/anything/without")
    requests = {e["path"]: e for e in probe.requests_to("httpbin.org", agent=unlimited)}
    assert requests["/headers"]["substituted"] == ["echo"] and "reason" not in requests["/headers"]
    assert "substituted" not in requests["/anything/without"], "a request without the stand-in got nothing"


def test_spawn_needs_no_secret_because_the_profiles_were_loaded_by_up(sandbox, probe):
    """Spawn only binds the instance's token to its profile's name and asks the proxy for its stand-ins: the hub, which never reads
    secrets, can do it."""
    spawned = sandbox.sh("agent spawn echo", env={"DEPLOY_TOKEN": ""}, timeout=300)  # the secret is unreadable now
    assert spawned.returncode == 0, spawned.stderr
    assert echoed_header(probe, "echo-1", '-H "X-Egzo-Secret: $DEPLOY_KEY"') == SECRET
    assert SECRET not in spawned.stdout + spawned.stderr


def test_the_agent_types_a_placeholder_and_the_proxy_swaps_it_for_the_secret_where_it_should_and_nowhere_else(sandbox, engine, probe):
    name, other, second = sandbox.spawn("login"), sandbox.spawn("plain"), sandbox.spawn("login")
    typed = engine.exec(probe.container(name).name, "printenv", "SITE_PASSWORD").stdout.strip()
    assert PLACEHOLDER.fullmatch(typed), "the placeholder is in the environment, the secret is nowhere"
    assert probe.env(second)["SITE_PASSWORD"] != typed, "each instance has a stand-in of its own"
    nothing_of_it_is_recorded(sandbox, engine, probe, SITE_SECRET, name)

    # Swapped only where the service says (fields: [password], headers: [X-Site-Key]): a site may echo any other field back
    header = probe.shell(name, '-H "X-Site-Key: $SITE_PASSWORD" -H "X-Other: $SITE_PASSWORD" https://httpbin.org/headers')
    assert json.loads(header.stdout)["headers"]["X-Site-Key"] == SITE_SECRET and json.loads(header.stdout)["headers"]["X-Other"] == typed
    form = probe.shell(name, '-d "username=$SITE_PASSWORD&password=$SITE_PASSWORD" https://httpbin.org/post')
    assert json.loads(form.stdout)["form"] == {"username": typed, "password": SITE_SECRET}, "the username box is echoed back: never swapped there"
    body = probe.shell(name, '-H "Content-Type: application/json" -d "{\\"username\\": \\"$SITE_PASSWORD\\", \\"password\\": \\"$SITE_PASSWORD\\"}" https://httpbin.org/anything/json')
    assert json.loads(body.stdout)["json"] == {"username": typed, "password": SITE_SECRET}
    query = probe.shell(name, '"https://httpbin.org/get?password=$SITE_PASSWORD"')
    assert json.loads(query.stdout)["args"] == {"password": typed}, "a query is not a field the placeholder goes in"
    assert SITE_SECRET not in query.stdout
    probe.curl(name, "https://httpbin.org/anything/nothing-typed")
    requests = {e["path"]: e for e in probe.requests_to("httpbin.org", agent=name)}
    assert requests["/headers"]["substituted"] == requests["/post"]["substituted"] == requests["/anything/json"]["substituted"] == ["login"], \
        "the audit names the service whose placeholder was swapped"
    assert "substituted" not in requests["/get"] and requests["/get"]["reason"]["code"] == "outside-fields" and "login" in requests["/get"]["reason"]["text"]
    assert "substituted" not in requests["/anything/nothing-typed"] and not any("injected" in e for e in requests.values())

    elsewhere = probe.shell(name, " ".join(probe.trust_site(name)) + ' -H "X-Site-Key: $SITE_PASSWORD" https://httpbingo.org/headers')  # only tunneled
    sent = json.loads(elsewhere.stdout)["headers"]["X-Site-Key"]
    assert PLACEHOLDER.fullmatch(sent if isinstance(sent, str) else sent[0]) and SITE_SECRET not in elsewhere.stdout, "not swapped on any other host"

    lacking = probe.shell(other, " ".join(probe.trust_site(other)) + f' -H "X-Site-Key: {typed}" https://httpbin.org/headers')  # only tunneled
    assert json.loads(lacking.stdout)["headers"]["X-Site-Key"] == typed, "not swapped for an agent whose profile lacks the service"
    borrowed = probe.shell(second, f'-H "X-Site-Key: {typed}" https://httpbin.org/headers')
    assert json.loads(borrowed.stdout)["headers"]["X-Site-Key"] == typed, "not swapped for another agent of the same profile"

    # a request that cannot be scanned is refused with the reason, the same way every time, and the refusal never hands the secret back
    post = 'curl -sS -m 25 -o /dev/null -w "%{http_code}" https://httpbin.org/post'
    container = probe.container(name).name
    assert engine.exec(container, "sh", "-c", f"head -c 2097152 /dev/zero | {post} --data-binary @-").stdout.strip() == "413"
    assert engine.exec(container, "sh", "-c", f'{post} -H "Content-Encoding: gzip" -d x').stdout.strip() == "415"
    denied = [e for e in probe.audit(agent=name, host="httpbin.org") if e.get("decision") == "deny"]
    assert len(denied) == 2 and all(e["event"] == "request" and e["reason"]["code"] == "placeholder" for e in denied)
    reasons = [e["reason"]["text"] for e in denied]
    assert any("1 MiB" in r for r in reasons) and any("compressed" in r for r in reasons)
    refused = engine.exec(container, "sh", "-c", 'curl -sS -m 25 -H "Content-Encoding: $SITE_PASSWORD" -d x https://httpbin.org/post')
    assert "compressed" in refused.stdout or "egzo:" in refused.stdout
    assert SITE_SECRET not in refused.stdout + refused.stderr and SITE_SECRET not in json.dumps(probe.audit())


def test_up_refuses_a_missing_secret_and_a_token_bound_to_the_wrong_service_before_creating_anything(live_project, engine, agent_image):
    p = live_project
    echo = document(agent_image, "echo")
    p.write(echo)
    missing = p.sh("project up", env={"DEPLOY_TOKEN": "", "SITE_SECRET": "x"})
    assert missing.returncode != 0 and "env/DEPLOY_TOKEN" in missing.stderr and engine.resources(p.name) == []

    # api.anthropic.com answers 401 to a subscription token sent as x-api-key: say so before starting anything
    p.write(spec(egress={"default": anthropic_profile()}, agents={"coder": custom(agent_image)}))
    oauth = p.sh("project up", env={"ANTHROPIC_API_KEY": "sk-ant-oat01-" + "x" * 60}, timeout=300)
    assert oauth.returncode != 0 and "OAuth" in oauth.stderr and "anthropic-oauth" in oauth.stderr
    assert "oat01" not in oauth.stderr and not engine.containers(p.name)
    wrong = {"allow": ["platform.claude.com"], "services": {"anthropic-oauth": "env/ANTHROPIC_API_KEY"}}
    p.write(spec(egress={"default": wrong}, agents={"coder": custom(agent_image)}))
    api = p.sh("project up", env={"ANTHROPIC_API_KEY": "sk-ant-api03-" + "x" * 60}, timeout=300)
    assert api.returncode != 0 and "API key" in api.stderr and "anthropic" in api.stderr
    assert "api03" not in api.stderr and not engine.containers(p.name)


def test_a_rotated_secret_reaches_the_proxy_without_recreating_anything_and_the_stand_ins_stay_and_pass_is_read_for_its_first_line(live_project, engine, agent_image, tmp_path):
    p = live_project
    make_certificates(p.root)
    both = document(agent_image, "echo", "login", sites=True)
    p.write(both)
    p.ok("project up", env={"DEPLOY_TOKEN": "first-value-0123456789", "SITE_SECRET": "site-first-0123456789"}, timeout=300)
    with serving(engine, p):  # after `up`, which made the egress network; gone before the fixture takes the project down
        probe = Probe(engine, p)
        echo, login = p.spawn("echo"), p.spawn("login")
        before = {s: probe.container(s).raw["Id"] for s in ("control", "proxy", echo, login)}
        placeholder = engine.exec(probe.container(login).name, "printenv", "SITE_PASSWORD").stdout.strip()

        p.ok("project up", env={"DEPLOY_TOKEN": "second-value-0123456789", "SITE_SECRET": "site-second-0123456789"}, timeout=300)
        assert {s: probe.container(s).raw["Id"] for s in ("control", "proxy", echo, login)} == before
        assert echoed_header(probe, echo, '-H "X-Egzo-Secret: $DEPLOY_KEY"') == "second-value-0123456789"
        assert engine.exec(probe.container(login).name, "printenv", "SITE_PASSWORD").stdout.strip() == placeholder, "it never changes, even if the secret is rotated"
        sent = json.loads(probe.shell(login, '-H "X-Site-Key: $SITE_PASSWORD" https://httpbin.org/headers').stdout)["headers"]["X-Site-Key"]
        assert sent == "site-second-0123456789", "a running agent gets the new value"

        p.retire()
        fake_pass = FakePass(tmp_path / "pass", **{"deploy/token": "first-line-secret-0123456789\nurl: https://example.com\n"})
        passed = spec(
            vaults={"main": {"backend": "pass"}},
            egress={"default": {"services": {"echo": {**ECHO, "credential": "main/deploy/token"}}}},
            agents={"coder": custom(agent_image)},
            proxy=upstream(),
        )
        p.write(passed)
        p.ok("project up", env=fake_pass.env, timeout=300)
        name = p.spawn("coder")
        assert echoed_header(probe, name, '-H "X-Egzo-Secret: $DEPLOY_KEY"') == "first-line-secret-0123456789"
