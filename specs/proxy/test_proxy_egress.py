# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""What an agent may reach through the proxy: the profile of its template (deny unless allowed), what the audit trail records about it,
`inspect` and wildcard services, and how instances are bound to their profile (and unbound). example.com, example.org and httpbin.org
are the specs' own stand-ins (sitekit.py), reached through the proxy under those names: no internet is needed. One project is up for the
whole module; the profiles are in proxykit.py and a spec spawns the one it is about."""

import json

import pytest

from proxykit import SECRET, Probe, document
from sitekit import make_certificates, serving

PROFILES = ("allow", "open", "none", "inspect", "wild", "wildsub")


@pytest.fixture(scope="module")
def sandbox(shared_project, engine):
    shared_project.env.update({"DEPLOY_TOKEN": SECRET, "SITE_SECRET": "unused"})
    make_certificates(shared_project.root)
    shared_project.up(document(engine.agent_image(), *PROFILES, sites=True))
    with serving(engine, shared_project):
        yield shared_project


@pytest.fixture(scope="module")
def probe(sandbox, engine):
    return Probe(engine, sandbox)


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox, engine):
    sandbox.retire()
    sandbox.write(document(engine.agent_image(), *PROFILES, sites=True))
    yield


@pytest.mark.smoke
def test_each_instance_gets_the_profile_of_its_template_and_every_decision_is_in_the_audit_trail(sandbox, probe):
    none, allow, open_ = sandbox.spawn("none"), sandbox.spawn("allow"), sandbox.spawn("open")  # spawned one after the other, long after the policy was loaded
    assert probe.tunnel(allow, "example.com").stdout == "200"
    refused = probe.status(allow, "example.org")
    assert refused.returncode != 0 and "403" in refused.stderr, "a host outside the profile is refused"
    reached = probe.status(none, "example.com")
    assert reached.returncode != 0 and "403" in reached.stderr, "a profile that allows nothing"
    assert probe.tunnel(open_, "example.org").stdout == "200", "allow * grants the whole internet through the proxy"
    assert probe.container(allow).labels["ai.egzo.service"] == "allow"

    events = probe.audit(agent=allow)
    allowed = next(e for e in events if e["host"] == "example.com" and e["event"] == "connect")
    assert allowed["decision"] == "allow" and allowed["mode"] == "tunnel" and allowed["protocol"] == "https"
    assert allowed["agent_id"] == probe.container(allow).labels["ai.egzo.instance-id"] and allowed["profile"] == "allow"
    assert "instance" not in allowed and "agent" not in allowed, "the instance id is the reference"
    denied = next(e for e in events if e["host"] == "example.org")
    assert denied["event"] == "connect" and denied["decision"] == "deny" and denied["profile"] == "allow"
    assert denied["reason"]["code"] == "not-in-profile" and denied["reason"]["text"], "a code for tools, a text for people"
    (closed,) = [e for e in events if e["conn"] == allowed["conn"] and e["event"] == "close"]
    assert closed["bytes_up"] > 0 and closed["bytes_down"] > 0 and "duration_ms" in closed and "decision" not in closed
    assert denied["conn"] != allowed["conn"], "each connection has an id of its own"
    assert not [e for e in events if e["event"] == "request"], "an allowed host is a tunnel and no path is logged"


def test_a_connect_target_that_is_no_host_name_is_refused_as_such_and_kept_out_of_the_audit_trail(sandbox, probe):
    open_ = sandbox.spawn("open")
    bad = "x" * 64 + ".example.com"  # a DNS label is at most 63 bytes: no host has this name, whatever the profile allows
    refused = probe.status(open_, bad)
    assert refused.returncode != 0 and "400" in refused.stderr
    (denied,) = [e for e in probe.audit(agent=open_) if e["event"] == "connect"]
    assert denied["decision"] == "deny" and denied["reason"]["code"] == "host" and denied["reason"]["text"]
    assert "host" not in denied, "the audit trail holds host names; what the agent asked for is in the reason's text"


def test_inspect_logs_the_method_path_and_status_and_a_wildcard_service_covers_what_its_pattern_says_and_an_exact_one_still_swaps(sandbox, probe):
    inspect, wild, wildsub = sandbox.spawn("inspect"), sandbox.spawn("wild"), sandbox.spawn("wildsub")
    probe.curl(inspect, "-o", "/dev/null", "https://example.com/some/page?q=zq9query")
    (request,) = probe.requests_to("example.com", inspect)
    assert request["method"] == "GET" and request["path"] == "/some/page" and request["status"] >= 200 and request["decision"] == "allow"
    connection = [e["event"] for e in probe.audit(agent=inspect) if e["conn"] == request["conn"]]
    assert connection == ["connect", "request", "close"], "a terminated host's requests belong to its connection, which is closed like a tunnel"
    assert next(e for e in probe.audit(agent=inspect) if e["conn"] == request["conn"])["mode"] == "inspect"
    assert "zq9query" not in json.dumps(probe.audit())

    probe.curl(wild, "-o", "/dev/null", "https://example.com/some/page?q=zq9query")
    echoed = probe.shell(wild, '-H "X-Egzo-Secret: $DEPLOY_KEY" https://httpbin.org/headers')
    assert json.loads(echoed.stdout)["headers"]["X-Egzo-Secret"] == SECRET, "the exact service still swaps where a wildcard one covers the host"
    assert [r["path"] for r in probe.requests_to("example.com", wild)] == ["/some/page"]
    assert [r["path"] for r in probe.requests_to("httpbin.org", wild)] == ["/headers"]
    assert "zq9query" not in json.dumps(probe.audit()) and SECRET not in json.dumps(probe.audit())

    assert probe.status(wildsub, "www.example.com").stdout in ("200", "301", "302", "404")
    assert [r["method"] for r in probe.requests_to("www.example.com", wildsub)] == ["GET"]
    for host in ("example.com", "example.org"):  # the pattern is for the names below it, as in `allow`
        refused = probe.status(wildsub, host)
        assert refused.returncode != 0 and "403" in refused.stderr, host


def test_the_bindings_of_instances_to_their_profile_follow_spawn_rm_and_the_restarts_of_the_proxy(sandbox, probe, engine):
    p = sandbox
    first, second = p.spawn("allow"), p.spawn("allow")
    borrowed = probe.env(first)["HTTPS_PROXY"]
    through = [*probe.trust_site(second), "--proxy", borrowed, "-o", "/dev/null", "-w", "%{http_code}", "https://example.com/"]
    assert probe.curl(second, *through).stdout == "200", "the proxy authenticates the credential"
    p.ok("agent rm --force", first)
    revoked = probe.curl(second, *through)
    assert revoked.returncode != 0 and "407" in revoked.stderr, "removing an instance makes its credentials stop working"

    # the bindings live in the proxy's memory: stop and start lose them, and `up` gives them back
    engine.run("stop", probe.container("proxy").name)
    engine.run("start", probe.container("proxy").name)
    p.ok("project up")
    assert probe.tunnel(second, "example.com").stdout == "200"

    # a restart through egzo uses the published profiles, not a file edited since, and an instance spawned after it gets its template's profile
    edited = document(engine.agent_image(), *PROFILES, sites=True)
    edited["egress"]["allow"] = {"allow": ["example.org"]}
    p.write(edited)  # edited, not applied by `up`
    p.ok("restart proxy")
    third = p.spawn("allow")
    assert probe.tunnel(second, "example.com").stdout == "200" and probe.tunnel(third, "example.com").stdout == "200"

    # the CA survives recreating the proxy, and the policy comes back
    def ca():
        reply = engine.exec(probe.container("proxy").name, "/egzo", "proxy", "request", "GET", "/policy")
        return json.loads(reply.stdout)["ca"]

    before, name = ca(), probe.container("proxy").name
    p.write(document(engine.agent_image(), *PROFILES, sites=True))
    p.ok("project up --recreate")
    assert probe.container("proxy").name == name and ca() == before
    assert probe.tunnel(second, "example.com").stdout == "200"


def test_a_changed_profile_reaches_a_running_instance_at_the_next_up_without_recreating_it(sandbox, probe, engine):
    allow = sandbox.spawn("allow")
    before = probe.container(allow).raw["Id"]
    refused = probe.status(allow, "example.org")
    assert refused.returncode != 0 and "403" in refused.stderr

    wider = document(engine.agent_image(), *PROFILES, sites=True)
    wider["egress"]["allow"] = {"allow": ["example.com", "example.org"]}
    sandbox.write(wider)
    try:
        sandbox.ok("project up", timeout=300)
        assert probe.container(allow).raw["Id"] == before, "the instance keeps running: the policy is the proxy's"
        assert sandbox.ps()[allow]["STALE"] == ""
        assert probe.tunnel(allow, "example.org").stdout == "200", "the newly allowed host is reached at once"
    finally:
        sandbox.write(document(engine.agent_image(), *PROFILES, sites=True))
        sandbox.ok("project up", timeout=300)
    narrowed = probe.status(allow, "example.org")
    assert narrowed.returncode != 0 and "403" in narrowed.stderr, "and taking it back closes it again"

