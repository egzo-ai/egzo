# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""The operator's commands on a project: `up --dry-run`, `rotate-ca`, `proxy log` and `proxy rules`, the operator API under /v1, and the
project lock (a lease held in the engine) with `project unlock`.

The first specs share one project that is up for the whole module (`sandbox`, with two egress profiles and a secret to rotate); the
last, which changes what exists, has its own. Staleness is in test_agent_stale.py and `up` itself in test_project_up_down.py."""

import json
import os
import re
import signal
import subprocess
import tempfile
import time

import pytest

from conftest import LABEL_PREFIX, clean_env
from sitekit import make_certificates, serving, upstream
from support import agent, custom, spec


def slow_holder(project, agent_image):
    """A project whose `up` takes long enough to kill while it holds the lock: building an agent image sleeps."""
    context = project.mkdir("slow-agent")
    (context / "Dockerfile").write_text(
        f"ARG BASE\nFROM ${{BASE}}\nRUN echo slow-holder-{project.name} && sleep 30\n"
    )
    return spec(agents={"slow": agent(harness="custom", build={"context": "./slow-agent", "args": {"BASE": agent_image}})})


def start_in_background(project, *args):
    environment = clean_env(dict(os.environ))
    environment.pop("EGZO_PROJECT_NAME", None)
    environment.update(project.env)
    environment["NO_COLOR"] = "1"
    return subprocess.Popen([project.egzo.binary, *args], cwd=project.root, env=environment,
                            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)


def lock_lease(engine, project):
    return next((c for c in engine.containers(project.name) if c.labels.get(f"{LABEL_PREFIX}kind") == "lock"), None)


def wait_for_lock(engine, project, timeout=30):
    deadline = time.time() + timeout
    while time.time() < deadline:
        lease = lock_lease(engine, project)
        if lease is not None:
            return lease
        time.sleep(0.1)
    raise AssertionError("the lock holder never took the project's lease")


def test_a_holder_killed_with_sigkill_does_not_hold_the_lock_until_its_lease_expires(live_project, engine, agent_image):
    p = live_project
    p.write(slow_holder(p, agent_image))
    holder = start_in_background(p, "project", "up")
    try:
        lease = wait_for_lock(engine, p)
        label = lease.labels[f"{LABEL_PREFIX}lock-holder"]
        assert f"pid {holder.pid} on " in label, f"the lease does not name the holder's pid: {label}"
        holder.kill()  # SIGKILL leaves no deferred release
        holder.wait(timeout=10)
        assert lock_lease(engine, p) is not None, "the lease is left behind by SIGKILL"

        started = time.time()
        result = p.sh("agent rm --force ghost", timeout=20)
        elapsed = time.time() - started
        assert result.returncode != 0 and "ghost" in result.stderr, (result.returncode, result.stderr)
        assert "waiting for another egzo command" not in result.stderr, result.stderr
        assert elapsed < 15, f"the next command waited {elapsed:.1f}s for the killed holder's lease"
        assert lock_lease(engine, p) is None, "the next command's lease was not released"
    finally:
        if holder.poll() is None:
            holder.kill()
            holder.wait(timeout=10)
        holder.stdout.close()
        holder.stderr.close()


def test_a_holder_sent_sigquit_dumps_goroutines_releases_the_lock_and_exits(live_project, engine, agent_image):
    p = live_project
    p.write(slow_holder(p, agent_image))
    holder = start_in_background(p, "project", "up")
    try:
        wait_for_lock(engine, p)
        holder.send_signal(signal.SIGQUIT)
        _, stderr = holder.communicate(timeout=15)
        assert holder.returncode == 2, f"SIGQUIT exited with {holder.returncode}, not 2"
        assert "goroutine " in stderr, f"SIGQUIT did not dump the goroutines:\n{stderr[-2000:]}"
        assert lock_lease(engine, p) is None, "SIGQUIT did not release the project lock"
    finally:
        if holder.poll() is None:
            holder.kill()
            holder.wait(timeout=10)
        if not holder.stdout.closed:
            holder.stdout.close()
        if not holder.stderr.closed:
            holder.stderr.close()


def test_a_command_waiting_for_the_lock_names_the_holder_and_its_age(sandbox, engine):
    p = sandbox
    holder = "another-command-elsewhere"
    labels = ["--label", f"{LABEL_PREFIX}project={p.name}", "--label", f"{LABEL_PREFIX}kind=lock",
              "--label", f"{LABEL_PREFIX}lock-holder={holder}", "--label", f"{LABEL_PREFIX}lock-expires={int(time.time()) + 3600}"]
    assert engine.run("create", "--name", f"{p.name}.lock", *labels, engine.agent_image()).returncode == 0
    time.sleep(1.1)  # the age is left out under a second; let the lease be old enough to name it
    with tempfile.TemporaryFile(mode="w+") as stderr:
        waiting = subprocess.Popen([p.egzo.binary, "agent", "rm", "--force", "ghost"], cwd=p.root,
                                   env={**clean_env(dict(os.environ)), **p.env, "NO_COLOR": "1"},
                                   stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=stderr, text=True)
        try:
            def waiting_line():
                stderr.flush()
                stderr.seek(0)
                return next((line for line in stderr.read().splitlines() if "waiting for another egzo command" in line), None)

            deadline = time.time() + 20
            line = None
            while time.time() < deadline and line is None and waiting.poll() is None:
                line = waiting_line()
                time.sleep(0.1)
            assert line is not None, f"no waiting message was printed (exit {waiting.poll()})"
            assert holder in line and re.search(r"for \d", line), f"the waiting message does not name the holder and its age: {line}"
            engine.run("rm", "-f", f"{p.name}.lock")
            waiting.wait(timeout=20)
        finally:
            if waiting.poll() is None:
                waiting.kill()
                waiting.wait(timeout=10)
            engine.run("rm", "-f", f"{p.name}.lock")


SECRETS = {"DEPLOY_TOKEN": "first-value", "API_SECRET": "very-secret-value-1234567890"}


@pytest.fixture(scope="module")
def sandbox(shared_project, engine):
    image = engine.agent_image()
    shared_project.env.update(SECRETS)
    make_certificates(shared_project.root)  # example.com is the specs' own stand-in (sitekit.py)
    shared_project.up(spec(
        egress={
            "default": {"allow": ["example.com", "docs.example.org"], "services": {"echo": {"hosts": ["example.net"], "placeholder": "ECHO_KEY", "headers": ["X-Key"], "credential": "env/DEPLOY_TOKEN"}}},
            "wide": {"extends": "default", "services": {"svc": {"hosts": ["api.test"], "placeholder": "SVC_KEY", "headers": ["x-key"], "credential": "env/API_SECRET"}}},
        },
        agents={"coder": custom(image), "reviewer": custom(image, egress="wide")},
        proxy=upstream(),
    ))
    with serving(engine, shared_project):
        yield shared_project


@pytest.fixture(autouse=True)
def start_from_no_instance(sandbox):
    sandbox.retire()
    yield


def sidecar(engine, project, service):
    return next(c for c in engine.containers(project.name) if c.labels.get(f"{LABEL_PREFIX}service") == service)


def test_up_dry_run_says_nothing_to_do_when_converged_sees_a_rotated_secret_and_a_restarted_proxy(sandbox, engine):
    p = sandbox
    p.spawn("coder")
    converged = p.sh("project up --dry-run")
    assert converged.returncode == 0 and converged.stdout.strip().splitlines()[-1] == "nothing to do"

    rotated = p.sh("project up --dry-run", env={"DEPLOY_TOKEN": "second-value"})
    assert rotated.returncode == 1 and "policy" in rotated.stdout, rotated.stdout
    assert "second-value" not in rotated.stdout + rotated.stderr, "a dry run never prints a secret"

    p.ok("restart proxy")
    assert p.sh("project up --dry-run").returncode == 0, "a proxy restarted through egzo keeps the dry run clean"


def test_rotate_ca_issues_a_new_ca_restarts_the_agents_and_the_proxy_still_serves_the_policy(sandbox, engine):
    p = sandbox
    name = p.spawn("coder")

    def ca():
        return engine.exec(engine.instance(p.name, name).name, "cat", "/etc/egzo/ca/ca.crt").stdout

    old, started = ca(), engine.instance(p.name, name).raw["State"]["StartedAt"]
    p.ok("project rotate-ca", timeout=300)
    new = ca()
    assert new.startswith("-----BEGIN CERTIFICATE-----") and new != old
    assert engine.instance(p.name, name).raw["State"]["StartedAt"] != started, "the agents that trust the CA are restarted"
    assert "nothing to do" in p.ok("project up").stdout
    # example.com is only tunneled: the agent checks the stand-in's certificate itself, against the specs' test CA (sitekit.py)
    container = engine.instance(p.name, name).name
    assert engine.put_file(container, p.root / "stub-ca.pem", "/tmp/site-ca.pem").returncode == 0
    reached = engine.exec(container, "sh", "-c", 'curl -sS -m 20 --cacert /tmp/site-ca.pem -o /dev/null -w "%{http_code}" https://example.com/')
    assert reached.stdout.strip() == "200", reached.stderr


def test_proxy_log_can_be_filtered_by_agent_and_proxy_rules_show_what_each_agent_may_reach_without_any_secret(sandbox, engine):
    p = sandbox
    coder, reviewer = p.spawn("coder"), p.spawn("reviewer")
    coder_id = engine.instance(p.name, coder).labels[f"{LABEL_PREFIX}instance-id"]
    reviewer_id = engine.instance(p.name, reviewer).labels[f"{LABEL_PREFIX}instance-id"]
    for name in (coder, reviewer):
        p.sh(f"exec {name} -- curl -sS -m 10 -o /dev/null", f"https://{name}.example.org/")
    both = [json.loads(line) for line in p.ok("proxy log").stdout.splitlines() if line.startswith("{")]
    assert {e["agent_id"] for e in both} >= {coder_id, reviewer_id}
    only = [json.loads(line) for line in p.ok("proxy log --agent", coder).stdout.splitlines() if line.startswith("{")]
    assert only and {e["agent_id"] for e in only} == {coder_id}

    rules = p.ok("proxy rules")
    assert "docs.example.org" in rules.stdout and "api.test" in rules.stdout
    assert "very-secret-value" not in rules.stdout + rules.stderr
    plain = p.ok("proxy rules --agent", coder).stdout
    assert "docs.example.org" in plain and "api.test" not in plain
    assert "api.test" in p.ok("proxy rules --agent", reviewer).stdout


def test_the_operator_api_lives_under_v1_and_the_unversioned_paths_are_gone(sandbox, engine):
    p = sandbox
    p.spawn("coder")

    def request(path):
        return subprocess.run(
            engine.command("exec", sidecar(engine, p, "control").name, "/egzo", "control", "request", "GET", path),
            text=True, capture_output=True, env={**os.environ, **engine.env},
        )

    versioned = request("/v1/agents")
    assert versioned.returncode == 0, versioned.stderr
    assert "coder-1" in versioned.stdout
    assert request("/agents").returncode != 0
    assert request("/healthz").returncode == 0, "the healthcheck is not versioned"


def test_up_publishes_templates_and_starts_no_agent_and_the_lock_is_a_lease_in_the_engine(live_project, engine, agent_image):
    p = live_project
    document = spec(agents={"coder": custom(agent_image), "second": custom(agent_image)})
    p.write(document)
    dry = p.sh("project up --dry-run")
    assert dry.returncode == 1 and "control" in dry.stdout and "create" in dry.stdout

    p.ok("project up", timeout=300)
    assert {c.labels[f"{LABEL_PREFIX}kind"] for c in engine.containers(p.name)} == {"control", "proxy"} and engine.instances(p.name) == []
    (p.root / "egzo.yaml").write_text("# emptied after up\n")
    assert p.spawn("second") == "second-1", "a published template can be spawned without the file's help"
    assert not (p.root / ".egzo").exists(), "the lock does not need the project directory"

    def lease():
        found = engine.run("ps", "-a", "--filter", f"name={p.name}.lock", "--format", "{{.Names}}").stdout.split()
        return found[0] if found else None

    assert lease() is None, "a finished command leaves no lease"
    assert p.sh("agent rm no-such-instance").returncode != 0 and lease() is None, "a failed command releases it too"

    def hold(holder, expires):
        labels = ["--label", f"{LABEL_PREFIX}project={p.name}", "--label", f"{LABEL_PREFIX}kind=lock",
                  "--label", f"{LABEL_PREFIX}lock-holder={holder}", "--label", f"{LABEL_PREFIX}lock-expires={expires}"]
        assert engine.run("create", "--name", f"{p.name}.lock", *labels, agent_image).returncode == 0

    hold("another-command", 9999999999)  # what another command that is changing the project does
    for command in ("project up", "project down --force"):
        refused = p.sh(command, timeout=300)
        assert refused.returncode != 0 and "another egzo command" in refused.stderr and "another-command" in refused.stderr, (command, refused.stderr)
    unlocked = p.ok("project unlock")
    assert "another-command" in unlocked.stdout and lease() is None, "unlock breaks the lease and says whose it was"
    p.write(document)
    p.ok("project up", timeout=300)

    hold("long-gone", 1)  # a lease whose time ran out is taken over
    assert p.spawn("coder", "taken") == "taken" and lease() is None
